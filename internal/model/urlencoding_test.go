package model

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// A key holding a byte XML cannot carry (ESC here) survives a listing only
// URL-encoded; the listing asks for that and decodes it, '+' as a space and
// %2B as a plus, the way S3 encodes them.
func TestListingsAskForAndDecodeURLEncodedKeys(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("encoding-type") != "url" {
			t.Errorf("listing sent without encoding-type=url: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>b</Name><Prefix>p%2F</Prefix><EncodingType>url</EncodingType><KeyCount>3</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>
<Contents><Key>p%2Fesc-%1B%5B31mred.txt</Key><Size>1</Size></Contents>
<Contents><Key>p%2Fa+b%2Bc.txt</Key><Size>1</Size></Contents>
<Contents><Key>p%2F100%25.txt</Key><Size>1</Size></Contents>
</ListBucketResult>`))
	})
	objs, err := fakeModel(t, f, false).ListObjects(context.Background(), "p/", BucketObject("b"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p/esc-\x1b[31mred.txt", "p/a b+c.txt", "p/100%.txt"}
	if len(objs) != len(want) {
		t.Fatalf("got %d objects", len(objs))
	}
	for i, o := range objs {
		if got := aws.ToString(o.Key); got != want[i] {
			t.Errorf("key %d = %q, want %q", i, got, want[i])
		}
	}
}

// A backend that ignores encoding-type answers raw keys and says nothing;
// those must be taken as they are — decoding them would turn "100%25" style
// names into something else.
func TestRawListingsAreNotDecoded(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>b</Name><KeyCount>1</KeyCount><IsTruncated>false</IsTruncated>
<Contents><Key>a+b%2B.txt</Key><Size>1</Size></Contents></ListBucketResult>`))
	})
	objs, err := fakeModel(t, f, false).ListObjects(context.Background(), "", BucketObject("b"))
	if err != nil || len(objs) != 1 {
		t.Fatalf("%v %d", err, len(objs))
	}
	if got := aws.ToString(objs[0].Key); got != "a+b%2B.txt" {
		t.Errorf("raw key decoded to %q", got)
	}
}

// The version browser lists by prefix, which also matches longer keys
// ("app.log.1"); once a page ends past the key it stops instead of paging
// through every sibling's history.
func TestListVersionsStopsPastTheKey(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>b</Name><Prefix>app.log</Prefix><IsTruncated>true</IsTruncated>
<NextKeyMarker>app.log.1</NextKeyMarker><NextVersionIdMarker>v9</NextVersionIdMarker>
<Version><Key>app.log</Key><VersionId>v2</VersionId><IsLatest>true</IsLatest><Size>1</Size><LastModified>2026-01-02T00:00:00.000Z</LastModified></Version>
<Version><Key>app.log</Key><VersionId>v1</VersionId><IsLatest>false</IsLatest><Size>1</Size><LastModified>2026-01-01T00:00:00.000Z</LastModified></Version>
<Version><Key>app.log.1</Key><VersionId>v9</VersionId><IsLatest>true</IsLatest><Size>1</Size><LastModified>2026-01-01T00:00:00.000Z</LastModified></Version>
</ListVersionsResult>`))
	})
	vs, err := fakeModel(t, f, false).ListVersions(context.Background(), BucketObject("b"), "app.log")
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 {
		t.Errorf("got %d versions, want app.log's 2", len(vs))
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests; want 1 (the listing had moved past the key)", n)
	}
}

// A key XML cannot carry never goes into a DeleteObjects body: MinIO reads
// such a body as a different key and reports the delete a success while the
// object stays. Every batch path sends it as its own DeleteObject, and the
// rest still go in one batch.
func TestBatchDeletesSendXMLUnsafeKeysAlone(t *testing.T) {
	esc := "c/esc-\x1b[31mred.txt"
	var mu sync.Mutex
	var bulkBodies []string
	var single []string
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			b, _ := io.ReadAll(r.Body)
			bulkBodies = append(bulkBodies, string(b))
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`))
		case r.Method == http.MethodDelete:
			key, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/b/"))
			single = append(single, key+"@"+r.URL.Query().Get("versionId"))
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	m := fakeModel(t, f, false)
	ctx := context.Background()
	check := func(name string, wantSingle string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(bulkBodies) != 1 || strings.Contains(bulkBodies[0], "esc-") || !strings.Contains(bulkBodies[0], "a.txt") {
			t.Errorf("%s: bulk bodies %q; want one, with a.txt and without the ESC key", name, bulkBodies)
		}
		if len(single) != 1 || single[0] != wantSingle {
			t.Errorf("%s: single deletes %q; want [%q]", name, single, wantSingle)
		}
		bulkBodies, single = nil, nil
	}

	if err := m.DeleteKeys(ctx, BucketObject("b"), []string{"a.txt", esc}); err != nil {
		t.Fatal(err)
	}
	check("DeleteKeys", esc+"@")

	if errs := m.DeleteKeysEach(ctx, BucketObject("b"), []string{esc, "a.txt"}); len(errs) != 0 {
		t.Fatal(errs)
	}
	check("DeleteKeysEach", esc+"@")

	n, fails, err := m.DeleteVersions(ctx, BucketObject("b"), []VersionRef{{Key: "a.txt", VersionID: "v1"}, {Key: esc, VersionID: "v2"}})
	if err != nil || len(fails) != 0 || n != 2 {
		t.Fatalf("DeleteVersions: %d %v %v", n, fails, err)
	}
	check("DeleteVersions", esc+"@v2")
}

func TestXMLUnsafe(t *testing.T) {
	for k, want := range map[string]bool{
		"plain.txt": false, "tab\there": false, "line\nbreak": false, "emoji 🦆": false,
		"esc\x1b": true, "nul\x00": true, "bad\xffutf8": true, "bell\a": true,
	} {
		if got := xmlUnsafe(k); got != want {
			t.Errorf("xmlUnsafe(%q) = %v, want %v", k, got, want)
		}
	}
}
