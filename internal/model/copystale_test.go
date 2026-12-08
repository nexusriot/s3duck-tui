package model

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
)

// staleCopyServer fakes enough of S3 for a multipart copy whose source is now
// actualSize bytes with ETag "fresh", recording each part's range and If-Match.
type staleCopyServer struct {
	mu        sync.Mutex
	ranges    []string
	ifMatch   []string
	completed bool
}

func newStaleCopyServer(t *testing.T, actualSize int64) (*staleCopyServer, *fakeS3) {
	t.Helper()
	sv := &staleCopyServer{}
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodHead:
			w.Header().Set("Content-Length", fmt.Sprint(actualSize))
			w.Header().Set("ETag", `"fresh"`)
			w.Header().Set("Content-Type", "text/csv")
		case r.Method == http.MethodGet && q.Has("tagging"):
			_, _ = w.Write([]byte(`<Tagging><TagSet></TagSet></Tagging>`))
		case r.Method == http.MethodPost && q.Has("uploads"):
			_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>U</UploadId></InitiateMultipartUploadResult>`))
		case r.Method == http.MethodPut && q.Has("partNumber"):
			sv.mu.Lock()
			sv.ranges = append(sv.ranges, r.Header.Get("x-amz-copy-source-range"))
			sv.ifMatch = append(sv.ifMatch, r.Header.Get("x-amz-copy-source-if-match"))
			sv.mu.Unlock()
			_, _ = w.Write([]byte(`<CopyPartResult><ETag>"p"</ETag></CopyPartResult>`))
		case r.Method == http.MethodPost && q.Has("uploadId"):
			sv.mu.Lock()
			sv.completed = true
			sv.mu.Unlock()
			_, _ = w.Write([]byte(`<CompleteMultipartUploadResult><ETag>"e-4"</ETag></CompleteMultipartUploadResult>`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	return sv, f
}

func shrinkCopyLimits(t *testing.T) {
	t.Helper()
	threshold, part := MultipartCopyThreshold, MultipartCopyPartSize
	t.Cleanup(func() { MultipartCopyThreshold, MultipartCopyPartSize = threshold, part })
	MultipartCopyThreshold = 5 << 20
	MultipartCopyPartSize = 5 << 20
}

// The ranges must cover the object as it is when the copy runs, not the size
// a listing reported. Planned from a stale 12 MiB, a 20 MiB object was copied
// as its first 12 MiB and the move then deleted the full source.
func TestMultipartCopyPlansFromTheCurrentSize(t *testing.T) {
	shrinkCopyLimits(t)
	sv, f := newStaleCopyServer(t, 20<<20)
	m := fakeModel(t, f, false)

	if err := m.CopyObjectSized(context.Background(), BucketObject("b"), BucketObject("b"), "src", "dst", 12<<20); err != nil {
		t.Fatal(err)
	}
	sv.mu.Lock()
	defer sv.mu.Unlock()
	sort.Strings(sv.ranges)
	want := []string{"bytes=0-5242879", "bytes=10485760-15728639", "bytes=15728640-20971519", "bytes=5242880-10485759"}
	if fmt.Sprint(sv.ranges) != fmt.Sprint(want) {
		t.Errorf("part ranges = %v\nwant (the current 20 MiB) %v", sv.ranges, want)
	}
	// Every part is conditional on the version the ranges were planned from.
	for i, im := range sv.ifMatch {
		if im != `"fresh"` {
			t.Errorf("part %d If-Match = %q, want \"fresh\"", i, im)
		}
	}
	if !sv.completed {
		t.Error("copy not completed")
	}
}

// A metadata save hands its own (possibly hours-old) attributes, size
// included; rewriting a large object in place from that size truncated it.
func TestMetadataSaveOfLargeObjectUsesCurrentSize(t *testing.T) {
	shrinkCopyLimits(t)
	sv, f := newStaleCopyServer(t, 20<<20)
	m := fakeModel(t, f, false)

	stale := ObjectMeta{Size: 12 << 20, ETag: "old", ContentType: "text/plain", UserMetadata: map[string]string{"k": "v"}}
	if err := m.PutObjectMeta(context.Background(), BucketObject("b"), "big.csv", stale); err != nil {
		t.Fatal(err)
	}
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if len(sv.ranges) != 4 {
		t.Errorf("%d parts, want 4 covering 20 MiB: %v", len(sv.ranges), sv.ranges)
	}
	// The new metadata is the caller's, not the HEAD's.
	var created *http.Request
	for _, r := range f.requests() {
		if r.Method == http.MethodPost && r.URL.Query().Has("uploads") {
			created = r
		}
	}
	if created == nil || created.Header.Get("Content-Type") != "text/plain" || created.Header.Get("x-amz-meta-k") != "v" {
		t.Errorf("multipart create did not carry the edited metadata: %v", created)
	}
}

// A bulk storage-class run HEADs each object to see whether it needs the
// change at all; the copy then reuses that HEAD. It used to ask again, so
// every key cost two HEADs and a COPY.
func TestSetStorageClassFromReusesTheCallersHead(t *testing.T) {
	var heads, copies int
	var sse, class string
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			heads++
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "":
			copies++
			sse = r.Header.Get("x-amz-server-side-encryption")
			class = r.Header.Get("x-amz-storage-class")
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"e"</ETag></CopyObjectResult>`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	m := fakeModel(t, f, false)

	head := ObjectMeta{Size: 7, SSE: "AES256"}
	if err := m.SetStorageClassFrom(context.Background(), BucketObject("b"), "k", "STANDARD_IA", head); err != nil {
		t.Fatal(err)
	}
	if heads != 0 || copies != 1 {
		t.Errorf("sent %d HEAD and %d COPY, want 0 and 1", heads, copies)
	}
	if class != "STANDARD_IA" {
		t.Errorf("storage class header = %q", class)
	}
	if sse != "AES256" {
		t.Errorf("the object's own encryption was not carried over: header %q", sse)
	}

	if err := m.SetStorageClassFrom(context.Background(), BucketObject("b"), "dir/", "STANDARD_IA", head); err == nil {
		t.Error("a folder key was accepted")
	}
	if err := m.SetStorageClassFrom(context.Background(), BucketObject("b"), "k", "", head); err == nil {
		t.Error("an empty class was accepted")
	}
}

// Reusing the caller's HEAD must not reintroduce the stale-size truncation:
// above the multipart threshold the source is read again and ranges are
// planned from what it is now.
func TestSetStorageClassFromStillRereadsBeforeAMultipartCopy(t *testing.T) {
	shrinkCopyLimits(t)
	sv, f := newStaleCopyServer(t, 20<<20)
	m := fakeModel(t, f, false)

	stale := ObjectMeta{Size: 12 << 20} // the caller's HEAD, an hour old
	if err := m.SetStorageClassFrom(context.Background(), BucketObject("b"), "k", "STANDARD_IA", stale); err != nil {
		t.Fatal(err)
	}
	if !sv.completed || len(sv.ranges) != 4 {
		t.Fatalf("completed=%v ranges=%v, want a 4-part copy of the 20 MiB object", sv.completed, sv.ranges)
	}
	heads := 0
	for _, r := range f.requests() {
		if r.Method == http.MethodHead {
			heads++
		}
	}
	if heads != 1 {
		t.Errorf("%d HEADs, want exactly the one that re-reads the source", heads)
	}
}

// Moving N files of known size costs N copies and one batched delete (no HEADs), deletes only what
// copied, and reports a failed copy against its own key.
func TestMoveFilesEachBatchesTheDeletes(t *testing.T) {
	var mu sync.Mutex
	var copies, deleteBatches, heads int
	var deleted []string
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodHead:
			heads++
			w.Header().Set("Content-Length", "3")
		case r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "":
			copies++
			if strings.HasSuffix(r.URL.Path, "/trash/k07") {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>no</Message></Error>`))
				return
			}
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"e"</ETag></CopyObjectResult>`))
		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			deleteBatches++
			var d deleteBody
			_ = xml.NewDecoder(r.Body).Decode(&d)
			for _, o := range d.Objects {
				deleted = append(deleted, o.Key)
			}
			_, _ = w.Write([]byte(`<DeleteResult></DeleteResult>`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	m := fakeModel(t, f, false)

	var moves []FileMove
	for i := 0; i < 25; i++ {
		moves = append(moves, FileMove{Src: fmt.Sprintf("k%02d", i), Dst: fmt.Sprintf("trash/k%02d", i), Size: 3})
	}
	// One whose size the caller does not know is read first.
	moves[3].Size = SizeUnknown
	errs := m.MoveFilesEach(context.Background(), BucketObject("b"), moves)

	if heads != 1 {
		t.Errorf("%d HEADs, want 1: a listed size needs no HEAD, only the unknown one does", heads)
	}

	if copies != 25 || deleteBatches != 1 {
		t.Errorf("%d copies and %d DeleteObjects, want 25 and 1", copies, deleteBatches)
	}
	if len(errs) != 1 || errs["k07"] == nil {
		t.Fatalf("errors = %v, want only k07", errs)
	}
	if len(deleted) != 24 {
		t.Errorf("%d sources deleted, want the 24 that copied", len(deleted))
	}
	for _, k := range deleted {
		if k == "k07" {
			t.Error("k07's copy failed, yet its source was deleted")
		}
	}
}

// A copy (move=false) between buckets writes every file into the destination
// bucket and deletes nothing; done hears about each file once.
func TestTransferFilesCopiesAcrossBucketsWithoutDeleting(t *testing.T) {
	var mu sync.Mutex
	var dsts []string
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "":
			if src := r.Header.Get("x-amz-copy-source"); !strings.HasPrefix(src, "src/") && !strings.HasPrefix(src, "/src/") {
				t.Errorf("copy source %q, want from bucket src", src)
			}
			dsts = append(dsts, r.URL.Path)
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"e"</ETag></CopyObjectResult>`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	m := fakeModel(t, f, false)
	var files []FileMove
	for i := 0; i < 5; i++ {
		files = append(files, FileMove{Src: fmt.Sprintf("a/%d", i), Dst: fmt.Sprintf("b/%d", i), Size: 1})
	}
	var done int
	errs := m.TransferFiles(context.Background(), BucketObject("src"), BucketObject("dst"), files, false, func(string, error) { done++ })
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	sort.Strings(dsts)
	if len(dsts) != 5 || dsts[0] != "/dst/b/0" {
		t.Errorf("copies to %v", dsts)
	}
	if done != 5 {
		t.Errorf("done called %d times, want 5", done)
	}
}

// A move canceled part-way still removes the source of every file whose copy
// the server confirmed: leaving those would put each file in two places, with
// no undo entry to say so, where the per-file loop left at most the one in
// flight. Files never copied keep their source and report the cancel.
func TestTransferFilesCanceledMoveDeletesWhatCopied(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var deleted []string
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "":
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"e"</ETag></CopyObjectResult>`))
		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			var d deleteBody
			_ = xml.NewDecoder(r.Body).Decode(&d)
			mu.Lock()
			for _, o := range d.Objects {
				deleted = append(deleted, o.Key)
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`<DeleteResult></DeleteResult>`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	m := fakeModel(t, f, false)
	var files []FileMove
	for i := 0; i < 40; i++ {
		files = append(files, FileMove{Src: fmt.Sprintf("k%02d", i), Dst: fmt.Sprintf("d/k%02d", i), Size: 1})
	}
	finished := 0
	errs := m.TransferFiles(ctx, BucketObject("b"), BucketObject("b"), files, true, func(_ string, err error) {
		if err == nil {
			if finished++; finished == 3 {
				cancel()
			}
		}
	})

	gone := map[string]bool{}
	for _, k := range deleted {
		gone[k] = true
	}
	moved := 0
	for _, f := range files {
		err, bad := errs[f.Src]
		switch {
		case !bad && !gone[f.Src]:
			t.Errorf("%s reported moved, but its source was not deleted", f.Src)
		case bad && gone[f.Src]:
			t.Errorf("%s failed (%v), yet its source was deleted", f.Src, err)
		case bad && !errors.Is(err, context.Canceled):
			t.Errorf("%s: %v, want the cancel", f.Src, err)
		case !bad:
			moved++
		}
	}
	if moved < 3 || moved == len(files) {
		t.Errorf("%d moved, want at least the 3 confirmed before the cancel and not all %d", moved, len(files))
	}
}

// A folder move whose copies partly fail still moves what did copy: those
// sources are removed, and only the failed ones stay, so running the move
// again carries on from where it stopped. Leaving every copied source behind
// put each of them in two places, and a re-run started from scratch — under
// a flaky network, a large folder never finished moving.
func TestMoveKeysFolderPartialFailureRemovesWhatCopied(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><Name>b</Name><IsTruncated>false</IsTruncated>`)
			for i := 0; i < 6; i++ {
				fmt.Fprintf(&b, `<Contents><Key>f/k%d</Key><Size>1</Size></Contents>`, i)
			}
			b.WriteString(`</ListBucketResult>`)
			_, _ = w.Write([]byte(b.String()))
		case r.Method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "":
			if strings.HasSuffix(r.URL.Path, "/g/k0") {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>no</Message></Error>`))
				return
			}
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"e"</ETag></CopyObjectResult>`))
		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			var d deleteBody
			_ = xml.NewDecoder(r.Body).Decode(&d)
			for _, o := range d.Objects {
				deleted = append(deleted, o.Key)
			}
			_, _ = w.Write([]byte(`<DeleteResult></DeleteResult>`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	m := fakeModel(t, f, false)
	n, err := m.MoveKeys(context.Background(), BucketObject("b"), BucketObject("b"), "f/", "g/", true, nil, nil)
	if err == nil {
		t.Fatal("a failed copy must still fail the move")
	}
	sort.Strings(deleted)
	for _, k := range deleted {
		if k == "f/k0" {
			t.Fatal("f/k0's copy failed, yet its source was deleted")
		}
	}
	// The first failure stops new copies starting, so how many landed depends
	// on timing; every one that did must be gone from the source.
	if len(deleted) != n {
		t.Errorf("%d copied but %d sources deleted (%v)", n, len(deleted), deleted)
	}
}
