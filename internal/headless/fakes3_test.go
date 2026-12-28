package headless

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 is the slice of the S3 REST API the headless commands use, in
// memory, path-style: enough to run ls / cat / cp / rm / presign end to end
// through the real SDK without an endpoint. It is not a general fake —
// anything it does not know answers 501, so a command that starts using a new
// call fails loudly here rather than passing against nothing.
type fakeS3 struct {
	mu      sync.Mutex
	buckets map[string]map[string][]byte
	srv     *httptest.Server
	// hold, when set, runs before each request is served (outside the
	// lock): a test parks a request there to act while it is in flight.
	hold func(*http.Request)
	// calls counts requests by kind (see kind), so a test can pin how many
	// round trips a command costs.
	calls map[string]int
}

// kind names a request the way a bill does: HEAD, LIST, PUT, GET, DELETE,
// BULKDELETE, COPY.
func kind(r *http.Request) string {
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && (q.Has("list-type") || q.Has("prefix") || q.Has("delimiter")):
		return "LIST"
	case r.Method == http.MethodPost && q.Has("delete"):
		return "BULKDELETE"
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		return "COPY"
	}
	return r.Method
}

func (f *fakeS3) count(k string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[k]
}

func (f *fakeS3) resetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = map[string]int{}
}

func newFakeS3(t *testing.T, buckets ...string) *fakeS3 {
	f := &fakeS3{buckets: map[string]map[string][]byte{}, calls: map[string]int{}}
	for _, b := range buckets {
		f.buckets[b] = map[string][]byte{}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeS3) put(bucket, key, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buckets[bucket][key] = []byte(body)
}

func (f *fakeS3) get(bucket, key string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.buckets[bucket][key]
	return string(b), ok
}

func (f *fakeS3) keys(bucket string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.buckets[bucket] {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var modTime = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func etag(b []byte) string {
	s := md5.Sum(b)
	return `"` + hex.EncodeToString(s[:]) + `"`
}

func writeXML(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter, head bool) {
	w.WriteHeader(http.StatusNotFound)
	if !head {
		_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>not found</Message></Error>`))
	}
}

type listResult struct {
	XMLName        xml.Name `xml:"ListBucketResult"`
	Name           string
	Prefix         string
	KeyCount       int
	IsTruncated    bool
	Contents       []listEntry
	CommonPrefixes []struct{ Prefix string }
}

type listEntry struct {
	Key          string
	LastModified string
	ETag         string
	Size         int64
	StorageClass string
}

// decodeChunked undoes aws-chunked framing ("<hex size>;chunk-signature=…\r\n
// <data>\r\n … 0;…\r\n<trailers>"), which the SDK uses for an unseekable body.
func decodeChunked(body []byte) []byte {
	var out []byte
	for len(body) > 0 {
		line, rest, ok := strings.Cut(string(body), "\r\n")
		if !ok {
			break
		}
		sizeHex, _, _ := strings.Cut(line, ";")
		n, err := strconv.ParseInt(strings.TrimSpace(sizeHex), 16, 64)
		if err != nil || n == 0 {
			break
		}
		out = append(out, rest[:n]...)
		body = []byte(rest[n+2:])
	}
	return out
}

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	if f.hold != nil {
		f.hold(r)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[kind(r)]++
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	bucket := parts[0]
	key := ""
	if len(parts) == 2 {
		key, _ = url.PathUnescape(parts[1])
	}
	q := r.URL.Query()

	if bucket == "" && r.Method == http.MethodGet {
		type b struct{ Name, CreationDate string }
		var res struct {
			XMLName xml.Name `xml:"ListAllMyBucketsResult"`
			Buckets []b      `xml:"Buckets>Bucket"`
		}
		names := make([]string, 0, len(f.buckets))
		for n := range f.buckets {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			res.Buckets = append(res.Buckets, b{n, modTime.Format(time.RFC3339)})
		}
		writeXML(w, res)
		return
	}
	objs, ok := f.buckets[bucket]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<Error><Code>NoSuchBucket</Code></Error>`))
		return
	}

	switch {
	case key == "" && r.Method == http.MethodGet && q.Has("location"):
		_, _ = w.Write([]byte(xml.Header + `<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></LocationConstraint>`))
	case key == "" && r.Method == http.MethodGet:
		prefix, delim := q.Get("prefix"), q.Get("delimiter")
		res := listResult{Name: bucket, Prefix: prefix}
		seen := map[string]bool{}
		var ks []string
		for k := range objs {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			if !strings.HasPrefix(k, prefix) {
				continue
			}
			if delim != "" {
				if i := strings.Index(k[len(prefix):], delim); i >= 0 {
					p := k[:len(prefix)+i+1]
					if !seen[p] {
						seen[p] = true
						res.CommonPrefixes = append(res.CommonPrefixes, struct{ Prefix string }{p})
					}
					continue
				}
			}
			res.Contents = append(res.Contents, listEntry{k, modTime.Format(time.RFC3339), etag(objs[k]), int64(len(objs[k])), "STANDARD"})
		}
		res.KeyCount = len(res.Contents) + len(res.CommonPrefixes)
		writeXML(w, res)
	case key == "" && r.Method == http.MethodPost && q.Has("delete"):
		var req struct {
			Objects []struct{ Key string } `xml:"Object"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = xml.Unmarshal(body, &req)
		for _, o := range req.Objects {
			delete(objs, o.Key)
		}
		writeXML(w, struct {
			XMLName xml.Name `xml:"DeleteResult"`
		}{})
	case r.Method == http.MethodGet && q.Has("tagging"):
		if _, ok := objs[key]; !ok {
			notFound(w, false)
			return
		}
		_, _ = w.Write([]byte(xml.Header + `<Tagging xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><TagSet><Tag><Key>team</Key><Value>data</Value></Tag></TagSet></Tagging>`))
	case r.Method == http.MethodHead || r.Method == http.MethodGet:
		data, ok := objs[key]
		if !ok {
			notFound(w, r.Method == http.MethodHead)
			return
		}
		w.Header().Set("ETag", etag(data))
		w.Header().Set("Last-Modified", modTime.Format(http.TimeFormat))
		w.Header().Set("Content-Type", "application/octet-stream")
		if m := r.Header.Get("If-Match"); m != "" && m != etag(data) {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte(`<Error><Code>PreconditionFailed</Code></Error>`))
			return
		}
		if rng := r.Header.Get("Range"); rng != "" && r.Method == http.MethodGet {
			http.ServeContent(w, r, "", modTime, bytes.NewReader(data))
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	case r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "":
		src, _ := url.PathUnescape(r.Header.Get("x-amz-copy-source"))
		sb, sk, _ := strings.Cut(strings.TrimPrefix(src, "/"), "/")
		data, ok := f.buckets[sb][sk]
		if !ok {
			notFound(w, false)
			return
		}
		objs[key] = append([]byte(nil), data...)
		writeXML(w, struct {
			XMLName      xml.Name `xml:"CopyObjectResult"`
			ETag         string
			LastModified string
		}{ETag: etag(data), LastModified: modTime.Format(time.RFC3339)})
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") ||
			strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
			body = decodeChunked(body)
		}
		objs[key] = body
		w.Header().Set("ETag", etag(body))
	case r.Method == http.MethodDelete:
		delete(objs, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, fmt.Sprintf("fake S3 does not do %s %s", r.Method, r.URL), http.StatusNotImplemented)
	}
}

// hangingServer answers nothing until release is closed.
func hangingServer(t *testing.T, release chan struct{}) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(srv.Close)
	return srv.URL
}
