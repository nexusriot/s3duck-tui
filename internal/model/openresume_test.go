package model

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// cuttingServer serves one object, cutting the body short (headers promise
// the whole length, the connection then drops) on the first cuts GETs. A
// ranged GET is answered from its offset; If-Match is honoured.
func cuttingServer(t *testing.T, body []byte, etag string, cuts int) (*fakeS3, *[]string) {
	var mu sync.Mutex
	var seen []string
	served := 0
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mu.Lock()
		seen = append(seen, fmt.Sprintf("range=%q if-match=%q", r.Header.Get("Range"), r.Header.Get("If-Match")))
		served++
		n := served
		mu.Unlock()
		if im := r.Header.Get("If-Match"); im != "" && im != `"`+etag+`"` {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte(`<Error><Code>PreconditionFailed</Code><Message>changed</Message></Error>`))
			return
		}
		from := 0
		if rg := r.Header.Get("Range"); rg != "" {
			from, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(body)-1, len(body)))
		}
		rest := body[from:]
		w.Header().Set("ETag", `"`+etag+`"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(rest)))
		if from > 0 {
			w.WriteHeader(http.StatusPartialContent)
		}
		if n <= cuts {
			_, _ = w.Write(rest[:len(rest)/3])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(rest)
	})
	return f, &seen
}

// A body cut mid-stream is picked up where it broke — a ranged GET pinned to
// the same ETag — so a download over a flaky link neither fails nor starts
// again from the first byte.
func TestOpenObjectResumesACutBody(t *testing.T) {
	body := bytes.Repeat([]byte("0123456789abcdef"), 4096)
	f, seen := cuttingServer(t, body, "v1", 2)
	m := fakeModel(t, f, false)

	r, _, err := m.OpenObject(context.Background(), BucketObject("b"), "k")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatalf("read: %v (requests %v)", err, *seen)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("got %d bytes, want %d intact", len(got), len(body))
	}
	if len(*seen) != 3 {
		t.Fatalf("requests %v, want the GET and two resumes", *seen)
	}
	for _, s := range (*seen)[1:] {
		if !strings.Contains(s, `range="bytes=`) || !strings.Contains(s, `if-match="\"v1\""`) {
			t.Errorf("resume %s: want a ranged GET pinned to the ETag", s)
		}
	}
}

// A body that keeps breaking fails after a bounded number of resumes, with
// the cut as the error — never a short body passed off as the whole object.
func TestOpenObjectGivesUpOnARepeatedlyCutBody(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 300000)
	f, seen := cuttingServer(t, body, "v1", 100)
	m := fakeModel(t, f, false)

	r, _, err := m.OpenObject(context.Background(), BucketObject("b"), "k")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err == nil {
		t.Fatalf("read %d of %d bytes without an error", len(got), len(body))
	}
	if len(*seen) != 1+openResumeMax {
		t.Errorf("%d requests, want 1 + %d resumes", len(*seen), openResumeMax)
	}
}

// An object replaced while its body was being read is not resumed: the
// ranged GET is pinned to the old ETag, the server refuses it, and the read
// fails rather than splicing the new object's tail onto the old one's head.
func TestOpenObjectDoesNotSpliceAReplacedObject(t *testing.T) {
	old := bytes.Repeat([]byte("o"), 90000)
	var mu sync.Mutex
	n := 0
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			w.Header().Set("ETag", `"old"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(old)))
			_, _ = w.Write(old[:1000])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		if r.Header.Get("If-Match") != `"old"` {
			t.Errorf("resume If-Match %q, want the first response's ETag", r.Header.Get("If-Match"))
		}
		// The object is "new" now.
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = w.Write([]byte(`<Error><Code>PreconditionFailed</Code><Message>changed</Message></Error>`))
	})
	m := fakeModel(t, f, false)
	r, _, err := m.OpenObject(context.Background(), BucketObject("b"), "k")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err == nil || !strings.Contains(err.Error(), "PreconditionFailed") {
		t.Fatalf("read %d bytes, err %v: want the refused resume", len(got), err)
	}
}
