//go:build integration

package model_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

func randomFile(t *testing.T, size int) (path string, data []byte) {
	t.Helper()
	data = make([]byte, size)
	_, _ = rand.New(rand.NewSource(int64(size))).Read(data)
	path = filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data
}

func TestIntegrationReadRangeOfAReplacedObject(t *testing.T) {
	m := testModel(t)
	ctx := context.Background()
	b := freshBucket(t, m, "s3duck-it-readrange")
	putObject(t, m, b, "k", "0123456789")
	r, err := m.ReadRange(ctx, b, "k", 3, 4, "")
	if err != nil || string(r.Data) != "3456" || r.Size != 10 || r.ETag == "" {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err = m.ReadRange(ctx, b, "k", 8, 4, r.ETag); err != nil || string(r.Data) != "89" {
		t.Fatalf("%+v %v", r, err)
	}
	putObject(t, m, b, "k", "abcdefghij")
	if _, err = m.ReadRange(ctx, b, "k", 0, 4, r.ETag); !errors.Is(err, model.ErrObjectChanged) {
		t.Errorf("after a replacement: %v", err)
	}
}

func TestIntegrationVerifyMultipart(t *testing.T) {
	for _, algo := range []string{"", "CRC32C", "SHA256"} {
		t.Run("checksum "+algo, func(t *testing.T) {
			m := testModelWithWrites(t, model.WriteOptions{ChecksumAlgorithm: algo})
			b := freshBucket(t, m, "s3duck-it-mpverify"+strings.ToLower(algo))
			path, data := randomFile(t, 12<<20+7)
			ctx := context.Background()
			if err := m.UploadFile(ctx, path, "k", b, nil); err != nil {
				t.Fatal(err)
			}
			res, err := m.VerifyLocalFile(ctx, b, "k", path)
			if err != nil || !res.Verified || !strings.Contains(res.Method, "3 × 5.0 MiB parts") {
				t.Fatalf("%+v %v", res, err)
			}
			data[9<<20] ^= 1
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if res, err = m.VerifyLocalFile(ctx, b, "k", path); err != nil || !res.Mismatch {
				t.Errorf("one bit flipped: %+v %v", res, err)
			}
		})
	}
}

func TestIntegrationObjectLock(t *testing.T) {
	m := testModel(t)
	ctx := context.Background()
	name := "s3duck-it-lock-" + time.Now().Format("150405.000000")[7:]
	b := &model.Object{Key: &name, Ot: model.Bucket}
	if _, err := m.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &name, ObjectLockEnabledForBucket: aws.Bool(true)}); err != nil {
		t.Skipf("no Object Lock here: %v", err)
	}
	if on, err := m.BucketLockEnabled(ctx, b); err != nil || !on {
		t.Fatalf("lock enabled: %v %v", on, err)
	}
	putObject(t, m, b, "k", "body")
	vs, err := m.ListVersions(ctx, b, "k")
	if err != nil || len(vs) != 1 {
		t.Fatalf("%v %v", vs, err)
	}
	ver := vs[0].VersionID
	t.Cleanup(func() {
		_ = m.PutObjectLegalHold(ctx, b, "k", ver, false)
		_ = m.PutObjectRetention(ctx, b, "k", ver, "", time.Time{}, true)
		_ = m.EmptyBucket(ctx, b)
		_ = m.DeleteBucket(&name)
	})
	if l, err := m.ObjectLock(ctx, b, "k", ver); err != nil || l != (model.ObjectLock{}) {
		t.Fatalf("nothing set: %+v %v", l, err)
	}

	until := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	if err := m.PutObjectRetention(ctx, b, "k", ver, model.LockGovernance, until, false); err != nil {
		t.Fatal(err)
	}
	if err := m.PutObjectLegalHold(ctx, b, "k", ver, true); err != nil {
		t.Fatal(err)
	}
	l, err := m.ObjectLock(ctx, b, "k", ver)
	if err != nil || l.Mode != model.LockGovernance || !l.Until.Equal(until) || !l.LegalHold {
		t.Fatalf("read back %+v %v", l, err)
	}
	if err := m.PutObjectRetention(ctx, b, "k", ver, model.LockGovernance, until.Add(time.Hour), false); err != nil {
		t.Errorf("extending: %v", err)
	}
	if err := m.PutObjectRetention(ctx, b, "k", ver, model.LockGovernance, until.Add(-time.Hour), false); err == nil {
		t.Error("shortened without the bypass")
	}
	err = m.DeleteVersion(ctx, b, "k", ver)
	if p := model.ExplainAuth(err); err == nil || p == nil || p.Code != "ObjectLocked" {
		t.Errorf("deleting a locked version: %v, explained as %+v", err, p)
	}
	if err := m.PutObjectRetention(ctx, b, "k", ver, "", time.Time{}, true); err != nil {
		t.Errorf("lifting with the bypass: %v", err)
	}
	if err := m.DeleteVersion(ctx, b, "k", ver); err == nil {
		t.Error("deleted under legal hold")
	}

	plain := freshBucket(t, m, "s3duck-it-nolock")
	putObject(t, m, plain, "k", "body")
	if on, err := m.BucketLockEnabled(ctx, plain); err != nil || on {
		t.Errorf("a bucket without it: %v %v", on, err)
	}
	if l, err := m.ObjectLock(ctx, plain, "k", ""); err != nil || l != (model.ObjectLock{}) {
		t.Errorf("a bucket without it: %+v %v", l, err)
	}
	if err := m.PutObjectLegalHold(ctx, plain, "k", "", true); !errors.Is(err, model.ErrNoObjectLock) {
		t.Errorf("a hold on a bucket without it: %v", err)
	}
}

func TestIntegrationLifecycleRoundTrip(t *testing.T) {
	m := testModel(t)
	ctx := context.Background()
	b := freshBucket(t, m, "s3duck-it-lifecycle")
	if l, err := m.BucketLifecycle(ctx, b); err != nil || l != nil {
		t.Fatalf("a new bucket: %+v %v", l, err)
	}
	doc, err := model.ParseLifecycle([]byte(`{"Rules":[{"ID":"logs","Status":"Enabled","Filter":{"Prefix":"logs/"},"Expiration":{"Days":30}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.PutBucketLifecycle(ctx, b, doc); err != nil {
		t.Fatal(err)
	}
	got, err := m.BucketLifecycle(ctx, b)
	if err != nil || got == nil || len(got.Rules) != 1 || got.Rules[0].ID != "logs" || aws.ToInt32(got.Rules[0].Expiration.Days) != 30 || got.Validate() != nil {
		t.Fatalf("read back %+v %v", got, err)
	}
	if err := m.PutBucketLifecycle(ctx, b, *got); err != nil {
		t.Errorf("what was read cannot be written back: %v", err)
	}
	if err := m.DeleteBucketLifecycle(ctx, b); err != nil {
		t.Fatal(err)
	}
	if l, err := m.BucketLifecycle(ctx, b); err != nil || l != nil {
		t.Errorf("after deleting: %+v %v", l, err)
	}

	cors, err := model.ParseCORS(model.CORSTemplates()[0].Doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.PutBucketCORS(ctx, b, cors); err != nil {
		t.Logf("CORS on this server: %v", err)
		return
	}
	if c, err := m.BucketCORS(ctx, b); err != nil || c == nil || !bytes.Equal(c.JSON(), cors.JSON()) {
		t.Errorf("CORS read back %+v %v", c, err)
	}
}

// partCounter is a proxy that counts the parts sent, and can cut the upload
// short after some of them.
type partCounter struct {
	sent    atomic.Int32
	stopAt  atomic.Int32
	stop    func()
	aborted atomic.Int32
}

func (p *partCounter) model(t *testing.T, state string, w model.WriteOptions) *model.Model {
	t.Helper()
	endpoint, region, access, secret := testCreds(t)
	target, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host // signed
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method == http.MethodDelete && q.Has("uploadId") {
			p.aborted.Add(1)
		}
		if r.Method == http.MethodPut && q.Has("partNumber") {
			n := p.sent.Add(1)
			if at := p.stopAt.Load(); at > 0 && n > at {
				// Read first: a server only sees the client leave after that.
				_, _ = io.Copy(io.Discard, r.Body)
				p.stop()
				<-r.Context().Done()
				return
			}
		}
		proxy.ServeHTTP(rw, r)
	}))
	t.Cleanup(srv.Close)
	cf := model.NewConfig(srv.URL, &region, access, secret, "", true, 0)
	cf.UploadState, cf.Name, cf.Write = state, "p", w
	m, err := model.NewModel(cf)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestIntegrationUploadResume(t *testing.T) {
	const size = 70<<20 + 3 // 15 parts
	for _, algo := range []string{"", "CRC32C"} {
		t.Run("checksum "+algo, func(t *testing.T) {
			state := t.TempDir()
			path, data := randomFile(t, size)
			p := &partCounter{}
			p.stopAt.Store(6)
			m := p.model(t, state, model.WriteOptions{ChecksumAlgorithm: algo})
			b := freshBucket(t, m, "s3duck-it-resumeup"+strings.ToLower(algo))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p.stop = cancel
			err := m.UploadFile(ctx, path, "big", b, nil)
			if !errors.Is(err, model.ErrUploadKept) {
				t.Fatalf("a cancelled upload: %v", err)
			}
			ups, err := m.ListMultipartUploads(b)
			kept := m.KeptUploads(b)
			if err != nil || len(kept) != 1 || p.aborted.Load() != 0 {
				t.Fatalf("on the server %v (%v), kept %v, %d aborted", ups, err, kept, p.aborted.Load())
			}

			p.stopAt.Store(0)
			before := p.sent.Load()
			var last, total int64
			if err := m.UploadFile(context.Background(), path, "big", b, func(w, n int64) { last, total = w, n }); err != nil {
				t.Fatal(err)
			}
			if sent := p.sent.Load() - before; sent >= 15 || sent < 9 {
				t.Errorf("the second attempt sent %d of 15 parts; 6 were there", sent)
			}
			if last != size || total != size {
				t.Errorf("progress ended at %d of %d", last, total)
			}
			got, err := m.GetObjectContent(context.Background(), b, "big", size+1)
			if err != nil || !bytes.Equal(got.Data, data) {
				t.Errorf("the object is not the file (%v)", err)
			}
			if kept := m.KeptUploads(b); len(kept) != 0 {
				t.Errorf("a finished upload is still recorded: %v", kept)
			}
		})
	}
}

func TestIntegrationUploadStartsOverForAChangedFile(t *testing.T) {
	const size = 65 << 20
	path, data := randomFile(t, size)
	p := &partCounter{}
	p.stopAt.Store(5)
	m := p.model(t, t.TempDir(), model.WriteOptions{})
	b := freshBucket(t, m, "s3duck-it-resumechanged")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.stop = cancel
	if err := m.UploadFile(ctx, path, "big", b, nil); !errors.Is(err, model.ErrUploadKept) {
		t.Fatal(err)
	}
	data[0] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(path, time.Now(), time.Now().Add(time.Minute))
	p.stopAt.Store(0)
	before := p.sent.Load()
	// CreateFile, so the conditional completion is covered too.
	if err := m.CreateFile(context.Background(), path, "big", b, nil); err != nil {
		t.Fatal(err)
	}
	if sent := p.sent.Load() - before; sent != 13 || p.aborted.Load() != 1 {
		t.Errorf("sent %d of 13 parts, aborted %d of 1 uploads", sent, p.aborted.Load())
	}
	got, err := m.GetObjectContent(context.Background(), b, "big", size+1)
	if err != nil || !bytes.Equal(got.Data, data) {
		t.Errorf("the object is not the changed file (%v)", err)
	}
	if err := m.CreateFile(context.Background(), path, "big", b, nil); !errors.Is(err, model.ErrExists) {
		t.Errorf("creating it again: %v", err)
	}
	if n := len(m.KeptUploads(b)); n != 0 {
		t.Errorf("%d uploads kept", n)
	}
}
