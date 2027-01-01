package model

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The two lists classify every exported method of Model. A new one has to be
// added to one of them, and a writer to TestReadOnlyRefusesEveryWriter too.
var modelReaders = strings.Fields(`
	BucketConfig ObjectChecksum VerifyLocalFile RemoteChecksums CurrentCredentials
	RefreshClient Region PlannedCopyKeys Conflicts GetObjectContent GetObjectHead
	OpenObject ReadRange GetVersionContent CurrentETag IsAWSEndpoint CallerIdentity
	ListObjectsStream ListObjects List ListStream ListBuckets HasPrefix
	ListMultipartUploads PrepareUpload ResolveDownloadObjects DownloadTarget
	PresignGetURL HeadObject ObjectTags ListVersionsUnder FindDeleted
	ListRemoteEntries ListVersions DownloadVersion ObjectACL BucketExposure
	PublicObjects BucketLockEnabled ObjectLock ObjectLocks BucketLifecycle
	BucketCORS KeptUploads RefreshBucketConfig`)

// writers calls each method that changes something, on a model.
func writers(m *Model, file string) map[string]func() error {
	ctx, b, k := context.Background(), BucketObject("b"), "k"
	first := func(errs map[string]error) error {
		for _, err := range errs {
			return err
		}
		return nil
	}
	return map[string]func() error{
		"DropStaleUploads": func() error {
			m.Cf.UploadState = filepath.Join(filepath.Dir(file), "uploads")
			st := uploadState{Endpoint: m.Cf.Url, Bucket: "b", Key: k, UploadID: "u", LocalPath: file}
			if err := st.save(m.statePath(st)); err != nil {
				return err
			}
			_, err := m.DropStaleUploads(ctx)
			return err
		},
		"PutObjectCannedACL": func() error { return m.PutObjectCannedACL(ctx, b, k, true) },
		"PutObjectRetention": func() error {
			return m.PutObjectRetention(ctx, b, k, "", LockGovernance, time.Now().Add(time.Hour), false)
		},
		"PutObjectLegalHold":    func() error { return m.PutObjectLegalHold(ctx, b, k, "", true) },
		"PutBucketLifecycle":    func() error { return m.PutBucketLifecycle(ctx, b, Lifecycle{}) },
		"DeleteBucketLifecycle": func() error { return m.DeleteBucketLifecycle(ctx, b) },
		"PutBucketCORS":         func() error { return m.PutBucketCORS(ctx, b, CORS{}) },
		"DeleteBucketCORS":      func() error { return m.DeleteBucketCORS(ctx, b) },
		"SetBucketVersioning":   func() error { return m.SetBucketVersioning(ctx, b, true) },
		"PutBucketTags":         func() error { return m.PutBucketTags(ctx, b, map[string]string{"a": "b"}) },
		"PutBytes":              func() error { return m.PutBytes(ctx, b, k, []byte("x"), ObjectContent{}) },
		"Delete":                func() error { return m.Delete(ctx, &k, b) },
		"DeleteKeys":            func() error { return m.DeleteKeys(ctx, b, []string{k}) },
		"DeleteKeysEach":        func() error { return first(m.DeleteKeysEach(ctx, b, []string{k})) },
		"DeleteKey":             func() error { return m.DeleteKey(ctx, k, b) },
		"EmptyBucket":           func() error { return m.EmptyBucket(ctx, b) },
		"DeleteBucket":          func() error { return m.DeleteBucket(b.Key) },
		"AbortMultipartUpload": func() error {
			return m.AbortMultipartUpload(b, k, "id")
		},
		"CreateBucket": func() error { n := "new"; return m.CreateBucket(&n, "", false) },
		"CreateFolder": func() error { n := "f/"; return m.CreateFolder(&n, b) },
		"Upload": func() error {
			return m.Upload(ctx, file, k, b, nil, func(int64, int64, int, int, string, string) {})
		},
		"UploadTargets": func() error {
			return m.UploadTargets(ctx, b, []UploadTarget{{LocalPath: file, RemotePath: k, Size: 1}}, 1, func(int64, int64, int, int, string, string) {})
		},
		"UploadFile":       func() error { return m.UploadFile(ctx, file, k, b, nil) },
		"UploadReader":     func() error { return m.UploadReader(ctx, strings.NewReader("x"), k, b) },
		"CreateFile":       func() error { return m.CreateFile(ctx, file, k, b, nil) },
		"CreateReader":     func() error { return m.CreateReader(ctx, strings.NewReader("x"), k, b) },
		"CreateBytes":      func() error { return m.CreateBytes(ctx, b, k, []byte("x"), ObjectContent{}) },
		"MakeBucketPublic": func() error { return m.MakeBucketPublic("b") },
		"PresignPutURL":    func() error { _, err := m.PresignPutURL(b, k, time.Minute); return err },
		"CopyObject":       func() error { return m.CopyObject(ctx, b, b, k, "k2") },
		"CopyObjectSized":  func() error { return m.CopyObjectSized(ctx, b, b, k, "k2", 1) },
		"CopyKeys":         func() error { _, err := m.CopyKeys(ctx, b, b, k, "k2", false, nil, nil); return err },
		"MoveKeys":         func() error { _, err := m.MoveKeys(ctx, b, b, k, "k2", false, nil, nil); return err },
		"MoveKeysOnly": func() error {
			_, err := m.MoveKeysOnly(ctx, b, b, "d/", "e/", map[string]bool{"e/k": true}, nil)
			return err
		},
		"MoveFilesEach": func() error { return first(m.MoveFilesEach(ctx, b, []FileMove{{Src: k, Dst: "k2"}})) },
		"TransferFiles": func() error {
			return first(m.TransferFiles(ctx, b, b, []FileMove{{Src: k, Dst: "k2"}}, false, nil))
		},
		"PutObjectMeta":   func() error { return m.PutObjectMeta(ctx, b, k, ObjectMeta{}) },
		"SetStorageClass": func() error { return m.SetStorageClass(ctx, b, k, "STANDARD_IA") },
		"SetStorageClassFrom": func() error {
			return m.SetStorageClassFrom(ctx, b, k, "STANDARD_IA", ObjectMeta{})
		},
		"RestoreObject": func() error { return m.RestoreObject(ctx, b, k, 1, "Standard") },
		"PutObjectTags": func() error { return m.PutObjectTags(ctx, b, k, map[string]string{"a": "b"}) },
		"DeleteVersions": func() error {
			_, fs, err := m.DeleteVersions(ctx, b, []VersionRef{{Key: k, VersionID: "v"}})
			if err == nil && len(fs) > 0 {
				err = fs[0].Err
			}
			return err
		},
		"Undelete": func() error { return m.Undelete(ctx, b, DeletedObject{Key: k, MarkerID: "v"}) },
		"UndeleteMany": func() error {
			_, fs, err := m.UndeleteMany(ctx, b, []DeletedObject{{Key: k, MarkerID: "v"}})
			if err == nil && len(fs) > 0 {
				err = fs[0].Err
			}
			return err
		},
		"RestoreVersion": func() error { return m.RestoreVersion(ctx, b, k, "v", "STANDARD") },
		"DeleteVersion":  func() error { return m.DeleteVersion(ctx, b, k, "v") },
	}
}

func TestEveryModelMethodIsClassified(t *testing.T) {
	known := map[string]bool{}
	for _, r := range modelReaders {
		known[r] = true
	}
	for w := range writers(nil, "") {
		if known[w] {
			t.Errorf("%s is listed as both a reader and a writer", w)
		}
		known[w] = true
	}
	typ := reflect.TypeOf(&Model{})
	have := map[string]bool{}
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		have[name] = true
		if !known[name] {
			t.Errorf("Model.%s is not classified: does it change anything on the server?", name)
		}
	}
	for name := range known {
		if !have[name] {
			t.Errorf("%s is listed, but Model has no such method", name)
		}
	}
}

// Every writer, on a read-only model, returns ErrReadOnly without a write
// having reached the server.
func TestReadOnlyRefusesEveryWriter(t *testing.T) {
	var mu sync.Mutex
	var wrote []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			mu.Lock()
			wrote = append(wrote, r.Method+" "+r.URL.String())
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		q := r.URL.Query()
		switch {
		case q.Has("versions"):
			_, _ = w.Write([]byte(`<ListVersionsResult><Name>b</Name><IsTruncated>false</IsTruncated><Version><Key>d/k</Key><VersionId>v</VersionId><IsLatest>true</IsLatest><Size>1</Size><LastModified>2026-01-01T00:00:00Z</LastModified></Version></ListVersionsResult>`))
		case q.Has("list-type"):
			_, _ = w.Write([]byte(`<ListBucketResult><Name>b</Name><IsTruncated>false</IsTruncated><Contents><Key>d/k</Key><Size>1</Size><LastModified>2026-01-01T00:00:00Z</LastModified></Contents></ListBucketResult>`))
		default:
			w.Header().Set("Content-Length", "1")
			w.Header().Set("ETag", `"x"`)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("x"))
			}
		}
	}))
	defer srv.Close()
	region := "us-east-1"
	cf := NewConfig(srv.URL, &region, "k", "s", "", true, 0)
	cf.ReadOnly = true
	m, err := NewModel(cf)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	calls := writers(m, file)
	names := make([]string, 0, len(calls))
	for n := range calls {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := calls[n](); !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s: %v, want ErrReadOnly", n, err)
		}
	}
	if len(wrote) > 0 {
		t.Errorf("writes reached the server: %v", wrote)
	}
	// Reading still works.
	if _, err := m.ListObjects(context.Background(), "", BucketObject("b")); err != nil {
		t.Errorf("listing a read-only profile: %v", err)
	}
	if _, err := m.PresignGetURL(BucketObject("b"), "k", time.Minute); err != nil {
		t.Errorf("a download link: %v", err)
	}
}
