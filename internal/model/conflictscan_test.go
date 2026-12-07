package model

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

// conflictServer answers HEADs from exists and listings from exists filtered
// by prefix (and delimiter), padding every page with junk keys and marking it
// truncated when endless is set — a prefix that holds far more than the
// candidates, like the root of a big bucket.
type conflictServer struct {
	mu      sync.Mutex
	exists  map[string]bool
	endless bool
	heads   int
	lists   []url.Values
}

func (c *conflictServer) handle(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		switch r.Method {
		case http.MethodHead:
			c.heads++
			key, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/b/"))
			if !c.exists[key] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", "1")
		case http.MethodGet:
			q := r.URL.Query()
			c.lists = append(c.lists, q)
			prefix, delim := q.Get("prefix"), q.Get("delimiter")
			var b strings.Builder
			b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><Name>b</Name>`)
			for k := range c.exists {
				if strings.HasPrefix(k, prefix) && (delim == "" || !strings.Contains(k[len(prefix):], delim)) {
					fmt.Fprintf(&b, "<Contents><Key>%s</Key><Size>1</Size></Contents>", k)
				}
			}
			if c.endless {
				for i := 0; i < 5; i++ {
					fmt.Fprintf(&b, "<Contents><Key>%sjunk-%d-%d</Key><Size>1</Size></Contents>", prefix, len(c.lists), i)
				}
				b.WriteString(`<IsTruncated>true</IsTruncated><NextContinuationToken>more</NextContinuationToken>`)
			} else {
				b.WriteString(`<IsTruncated>false</IsTruncated>`)
			}
			b.WriteString(`</ListBucketResult>`)
			_, _ = w.Write([]byte(b.String()))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}
}

func names(prefix string, n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("%sf%03d.txt", prefix, i))
	}
	return out
}

func TestConflictsChoosesTheCheapestBoundedScan(t *testing.T) {
	ctx := context.Background()

	t.Run("a handful of keys is probed with HEADs", func(t *testing.T) {
		c := &conflictServer{exists: map[string]bool{"d/f001.txt": true}}
		m := fakeModel(t, newFakeS3(t, c.handle(t)), false)
		got, err := m.Conflicts(ctx, BucketObject("b"), names("d/", conflictHeadLimit-1))
		if err != nil || !slices.Equal(got, []string{"d/f001.txt"}) {
			t.Fatalf("%v %v", got, err)
		}
		if c.heads != conflictHeadLimit-1 || len(c.lists) != 0 {
			t.Errorf("%d HEADs, %d LISTs", c.heads, len(c.lists))
		}
	})

	t.Run("a batch is one listing of the names' common stem", func(t *testing.T) {
		c := &conflictServer{exists: map[string]bool{"d/f001.txt": true, "d/f039.txt": true, "d/other.txt": true}}
		m := fakeModel(t, newFakeS3(t, c.handle(t)), false)
		got, err := m.Conflicts(ctx, BucketObject("b"), names("d/", 40))
		if err != nil || !slices.Equal(got, []string{"d/f001.txt", "d/f039.txt"}) {
			t.Fatalf("%v %v", got, err)
		}
		if c.heads != 0 || len(c.lists) != 1 || c.lists[0].Get("prefix") != "d/f0" || c.lists[0].Get("encoding-type") != "url" {
			t.Errorf("%d HEADs, LISTs %v; want one listing of prefix d/f0", c.heads, c.lists)
		}
	})

	t.Run("a prefix holding far more stops early and falls back", func(t *testing.T) {
		// The root of a big bucket: every listing is endless. The scan must
		// give up after a bounded number of pages and still answer exactly.
		c := &conflictServer{exists: map[string]bool{"f001.txt": true}, endless: true}
		m := fakeModel(t, newFakeS3(t, c.handle(t)), false)
		got, err := m.Conflicts(ctx, BucketObject("b"), names("", 40))
		if err != nil || !slices.Equal(got, []string{"f001.txt"}) {
			t.Fatalf("%v %v", got, err)
		}
		pages := conflictListPages(40)
		if len(c.lists) != 2*pages {
			t.Errorf("%d LISTs, want %d (two capped scans)", len(c.lists), 2*pages)
		}
		if c.lists[pages].Get("delimiter") != "/" {
			t.Errorf("second scan %v, want a delimited listing", c.lists[pages])
		}
		if c.heads != 40 {
			t.Errorf("%d HEADs, want 40 for what the listings could not answer", c.heads)
		}
	})

	t.Run("keys in several folders: one listing of the subtree", func(t *testing.T) {
		// A copied folder's destination: nested keys under one prefix.
		var keys []string
		for _, d := range []string{"t/a/", "t/b/", "t/b/c/"} {
			keys = append(keys, names(d, 10)...)
		}
		c := &conflictServer{exists: map[string]bool{"t/b/c/f003.txt": true}}
		m := fakeModel(t, newFakeS3(t, c.handle(t)), false)
		got, err := m.Conflicts(ctx, BucketObject("b"), keys)
		if err != nil || !slices.Equal(got, []string{"t/b/c/f003.txt"}) {
			t.Fatalf("%v %v", got, err)
		}
		if c.heads != 0 || len(c.lists) != 1 || c.lists[0].Get("prefix") != "t/" {
			t.Errorf("%d HEADs, LISTs %v", c.heads, c.lists)
		}
	})
}

func TestLongestCommonPrefix(t *testing.T) {
	for _, tc := range []struct {
		keys []string
		want string
	}{
		{[]string{"a/f1", "a/f2"}, "a/f"},
		{[]string{"x", "y"}, ""},
		{[]string{"só", "sø"}, "s"}, // not half of a two-byte rune
		{[]string{"only"}, "only"},
	} {
		if got := longestCommonPrefix(tc.keys); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.keys, got, tc.want)
		}
	}
}
