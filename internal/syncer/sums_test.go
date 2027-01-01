package syncer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// sumsS3 lists and HEADs objects, and counts the HEADs.
type sumsS3 struct {
	mu    sync.Mutex
	objs  map[string]sumsObj // "bucket/key"
	heads []string
	srv   *httptest.Server
}

type sumsObj struct {
	body string
	etag string // "" is the body's MD5
	kms  bool
	// sha256 is a stored checksum, reported by a HEAD.
	sha256 string
}

func (o sumsObj) tag() string {
	if o.etag != "" {
		return o.etag
	}
	return md5Hex(o.body)
}

func md5Hex(s string) string { h := md5.Sum([]byte(s)); return hex.EncodeToString(h[:]) }

func newSumsS3(t *testing.T, objs map[string]sumsObj) (*sumsS3, *model.Model) {
	t.Helper()
	f := &sumsS3{objs: objs}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	region := "us-east-1"
	m, err := model.NewModel(model.NewConfig(f.srv.URL, &region, "AKIDEXAMPLE", "secret", "", true, 0))
	if err != nil {
		t.Fatal(err)
	}
	return f, m
}

func (f *sumsS3) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.Trim(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodHead:
		f.heads = append(f.heads, path)
		o, ok := f.objs[path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"`+o.tag()+`"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(o.body)))
		if o.kms {
			w.Header().Set("X-Amz-Server-Side-Encryption", "aws:kms")
		}
		if o.sha256 != "" {
			w.Header().Set("X-Amz-Checksum-Sha256", o.sha256)
			w.Header().Set("X-Amz-Checksum-Type", "FULL_OBJECT")
		}
	case r.URL.Query().Has("list-type"):
		prefix := path + "/" + r.URL.Query().Get("prefix")
		var keys []string
		for k := range f.objs {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><KeyCount>%d</KeyCount><IsTruncated>false</IsTruncated>`, len(keys))
		for _, k := range keys {
			fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size><ETag>&quot;%s&quot;</ETag><LastModified>2026-07-30T12:00:00Z</LastModified></Contents>`,
				strings.TrimPrefix(k, path+"/"), len(f.objs[k].body), f.objs[k].tag())
		}
		fmt.Fprint(w, `</ListBucketResult>`)
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func localTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func planned(t *testing.T, m *model.Model, spec Spec) []string {
	t.Helper()
	spec.Checksum = true
	src, dst, err := Collect(context.Background(), m, spec)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Dir == Both {
		var out []string
		for _, op := range PlanTwoWay(src, dst, nil, ConflictPolicy(0), false).Ops {
			out = append(out, op.Rel)
		}
		return out
	}
	return opKeys(Plan(src, dst, false))
}

// A checksum sync used to send a HEAD per common file. The listing has the
// ETags already, so only a file they do not vouch for may cost one.
func TestChecksumSyncAsksOnlyAboutWhatTheListingLeavesOpen(t *testing.T) {
	kms := "0123456789abcdef0123456789abcdef"
	objs := map[string]sumsObj{
		"b/p/same.txt":    {body: "same"},
		"b/p/same2.txt":   {body: "same2"},
		"b/p/changed.txt": {body: "OLD!"},
		// Same content, but the ETag cannot show it: only a HEAD can.
		"b/p/kms.txt": {body: "kms", etag: kms, kms: true},
	}
	files := map[string]string{"same.txt": "same", "same2.txt": "same2", "changed.txt": "NEW!"}
	for _, tc := range []struct {
		name string
		spec Spec
	}{
		{"upload", Spec{Dir: Upload, DstBucket: model.BucketObject("b"), DstPrefix: "p/"}},
		{"download", Spec{Dir: Download, SrcBucket: model.BucketObject("b"), SrcPrefix: "p/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, m := newSumsS3(t, objs)
			tc.spec.LocalDir = localTree(t, files)
			got := planned(t, m, tc.spec)
			want := []string{"update:changed.txt"}
			if tc.spec.Dir == Download {
				want = []string{"create:kms.txt", "update:changed.txt"}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("plan %v, want %v", got, want)
			}
			if !reflect.DeepEqual(f.heads, []string{"b/p/changed.txt"}) {
				t.Errorf("HEADs %v, want only the changed file", f.heads)
			}
		})
	}
}

// An ETag that is not the content's MD5 must not read as "changed".
func TestChecksumSyncTrustsTheStoredSumOverAForeignETag(t *testing.T) {
	dir := localTree(t, map[string]string{"kms.txt": "kms"})
	sum, err := model.LocalChecksum(filepath.Join(dir, "kms.txt"), "SHA256")
	if err != nil {
		t.Fatal(err)
	}
	f, m := newSumsS3(t, map[string]sumsObj{
		"b/kms.txt": {body: "kms", etag: "0123456789abcdef0123456789abcdef", kms: true, sha256: sum},
	})
	if got := planned(t, m, Spec{Dir: Upload, LocalDir: dir, DstBucket: model.BucketObject("b")}); len(got) != 0 {
		t.Errorf("an unchanged file is planned: %v", got)
	}
	if len(f.heads) != 1 {
		t.Errorf("HEADs %v, want one", f.heads)
	}
}

func TestChecksumSyncBetweenBuckets(t *testing.T) {
	multi := "0123456789abcdef0123456789abcdef-3"
	f, m := newSumsS3(t, map[string]sumsObj{
		"a/same.txt": {body: "same"}, "b/same.txt": {body: "same"},
		"a/parts.bin": {body: "parts", etag: multi}, "b/parts.bin": {body: "parts", etag: multi},
		"a/changed.txt": {body: "new"}, "b/changed.txt": {body: "old"},
		// An ETag made from the time and the size: equal, and no proof.
		"a/odd.txt": {body: "new", etag: "65b8-3"}, "b/odd.txt": {body: "old", etag: "65b8-3"},
	})
	got := planned(t, m, Spec{Dir: Remote, SrcBucket: model.BucketObject("a"), DstBucket: model.BucketObject("b")})
	if !reflect.DeepEqual(got, []string{"update:changed.txt"}) {
		t.Errorf("plan %v", got)
	}
	for _, h := range f.heads {
		if strings.Contains(h, "same") || strings.Contains(h, "parts") {
			t.Errorf("HEAD of %s, whose ETags match", h)
		}
	}
	asked := strings.Join(f.heads, " ")
	for _, k := range []string{"a/changed.txt", "b/changed.txt", "a/odd.txt", "b/odd.txt"} {
		if !strings.Contains(asked, k) {
			t.Errorf("%s was not looked at", k)
		}
	}
}

// Two profiles: each side's HEADs go to its own account.
func TestChecksumCompareAcrossProfiles(t *testing.T) {
	fa, ma := newSumsS3(t, map[string]sumsObj{"a/x.txt": {body: "new"}})
	fb, mb := newSumsS3(t, map[string]sumsObj{"b/x.txt": {body: "old"}})
	got := planned(t, ma, Spec{Dir: Remote, SrcBucket: model.BucketObject("a"), DstBucket: model.BucketObject("b"), DstModel: mb})
	if !reflect.DeepEqual(got, []string{"update:x.txt"}) {
		t.Errorf("plan %v", got)
	}
	if !reflect.DeepEqual(fa.heads, []string{"a/x.txt"}) || !reflect.DeepEqual(fb.heads, []string{"b/x.txt"}) {
		t.Errorf("HEADs %v and %v", fa.heads, fb.heads)
	}
}

// Under SSE-KMS no ETag is an MD5: after etagMisses files the MD5s stop.
func TestMatchLocalETagsGivesUp(t *testing.T) {
	files, remote, rels := map[string]string{}, map[string]model.SyncEntry{}, []string{}
	for i := 0; i < etagMisses+5; i++ {
		rel := fmt.Sprintf("f%02d", i)
		files[rel], rels = rel, append(rels, rel)
		remote[rel] = model.SyncEntry{Rel: rel, ETag: "0123456789abcdef0123456789abcdef"}
	}
	md5s := map[string]string{}
	open := matchLocalETags(context.Background(), localTree(t, files), rels, remote, map[string]string{}, md5s)
	if len(open) != len(rels) || len(md5s) != etagMisses {
		t.Errorf("%d open, %d hashed; want %d and %d", len(open), len(md5s), len(rels), etagMisses)
	}
}

// A file uploaded in parts has no MD5 in the listing, but its ETag can be made
// from the local copy: no request, and no upload because only the time differs.
func TestChecksumSyncRecognisesAMultipartUpload(t *testing.T) {
	const part = 5 << 20
	body := strings.Repeat("0123456789abcdef", 6<<20/16)
	a, b := md5.Sum([]byte(body[:part])), md5.Sum([]byte(body[part:]))
	tag := md5Hex(string(a[:])+string(b[:])) + "-2"
	f, m := newSumsS3(t, map[string]sumsObj{
		"b/same.bin":    {body: body, etag: tag},
		"b/changed.bin": {body: body, etag: tag},
	})
	dir := localTree(t, map[string]string{"same.bin": body, "changed.bin": "X" + body[1:]})
	if got := planned(t, m, Spec{Dir: Upload, LocalDir: dir, DstBucket: model.BucketObject("b")}); !reflect.DeepEqual(got, []string{"update:changed.bin"}) {
		t.Errorf("plan %v, want the changed file alone", got)
	}
	for _, h := range f.heads {
		if strings.Contains(h, "same") {
			t.Errorf("HEAD of %s, whose ETag matches", h)
		}
	}
}
