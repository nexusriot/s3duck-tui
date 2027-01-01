package pager

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// memSource is an object in memory whose version is its generation.
type memSource struct {
	data  []byte
	gen   int
	reads int
	stats int
	// noSize leaves the size out of the replies.
	noSize bool
}

func (s *memSource) put(data string) { s.data, s.gen = []byte(data), s.gen+1 }
func (s *memSource) etag() string    { return fmt.Sprint(s.gen) }

func (s *memSource) Range(_ context.Context, off, n int64, etag string) (model.ObjectRange, error) {
	s.reads++
	if etag != "" && etag != s.etag() {
		return model.ObjectRange{}, model.ErrObjectChanged
	}
	r := model.ObjectRange{ETag: s.etag(), Size: int64(len(s.data))}
	if s.noSize {
		r.Size = -1
	}
	if off < int64(len(s.data)) {
		r.Data = s.data[off:min(off+n, int64(len(s.data)))]
	}
	return r, nil
}
func (s *memSource) Stat(context.Context) (string, int64, error) {
	s.stats++
	return s.etag(), int64(len(s.data)), nil
}

var ctx = context.Background()

// walk pages from one end to the other and returns the pieces in order.
func walk(t *testing.T, p *Pager, back bool) []Page {
	t.Helper()
	var out []Page
	var pg Page
	var err error
	if back {
		pg, err = p.End(ctx)
	} else {
		pg, err = p.Forward(ctx, 0)
	}
	for {
		if err != nil {
			t.Fatal(err)
		}
		if len(out) > 10000 {
			t.Fatal("paging does not end")
		}
		if back {
			out = append([]Page{pg}, out...)
			if pg.First {
				return out
			}
			pg, err = p.Backward(ctx, pg.From)
		} else {
			out = append(out, pg)
			if pg.Last {
				return out
			}
			pg, err = p.Forward(ctx, pg.To)
		}
	}
}

// Every byte appears once, in both directions, and lines and characters are
// whole across page and chunk borders.
func TestPagesCoverTheObject(t *testing.T) {
	var lines strings.Builder
	for i := range 40000 {
		fmt.Fprintf(&lines, "line %d žluťoučký kůň 🦆 %s\n", i, strings.Repeat("x", i%50))
	}
	docs := map[string]string{
		"lines":           lines.String(),
		"no last newline": lines.String() + "the end",
		"one page":        "a\nb\n",
		"empty":           "",
		"exactly a page":  strings.Repeat("x", PageBytes-1) + "\n",
		"a huge line":     "start\n" + strings.Repeat("🦆", 100000) + "\nend\n",
	}
	for name, doc := range docs {
		for _, noSize := range []bool{false, true} {
			for _, back := range []bool{false, true} {
				src := &memSource{data: []byte(doc), noSize: noSize}
				pages := walk(t, New(src, "", int64(len(doc))), back)
				var all []byte
				for i, pg := range pages {
					if pg.From != int64(len(all)) || pg.To != pg.From+int64(len(pg.Data)) || len(pg.Data) > PageBytes {
						t.Fatalf("%s back=%v: page %d is [%d,%d) with %d bytes, after %d", name, back, i, pg.From, pg.To, len(pg.Data), len(all))
					}
					all = append(all, pg.Data...)
					if !utf8.Valid(pg.Data) {
						t.Errorf("%s back=%v: page %d splits a character", name, back, i)
					}
					if !pg.Last && !pg.Cut && !bytes.HasSuffix(pg.Data, []byte("\n")) {
						t.Errorf("%s back=%v: page %d splits a line without saying so", name, back, i)
					}
				}
				if string(all) != doc {
					t.Errorf("%s back=%v: the pages do not add up to the object", name, back)
				}
			}
		}
	}
}

func TestPagerCachesAndPinsTheVersion(t *testing.T) {
	src := &memSource{data: bytes.Repeat([]byte("0123456789abcde\n"), 1<<16)} // 1 MiB
	p := New(src, "", -1)
	walk(t, p, false)
	if src.reads > 5 { // one more than the chunks, to look past the end
		t.Errorf("%d reads for 4 chunks", src.reads)
	}
	before := src.reads
	walk(t, p, true)
	if src.reads != before {
		t.Errorf("paging back over cached chunks read %d more times", src.reads-before)
	}
	src.put("replaced")
	if _, err := New(src, "0", -1).Forward(ctx, 0); !errors.Is(err, model.ErrObjectChanged) {
		t.Errorf("a page of a replaced object: %v", err)
	}
	// Old chunks are dropped.
	big := New(&memSource{data: make([]byte, 40*chunkBytes)}, "", -1)
	big.Binary = true
	walk(t, big, false)
	if len(big.cache) > cachedChunks || len(big.order) != len(big.cache) {
		t.Errorf("%d chunks cached", len(big.cache))
	}
}

func TestLineStart(t *testing.T) {
	long := strings.Repeat("y", chunkBytes)
	doc := "one\n" + long + "\nthree\nfour\n"
	for _, c := range []struct {
		doc  string
		n    int
		want string
	}{
		{doc, 1, "four\n"}, {doc, 2, "three\nfour\n"}, {doc, 3, long + "\nthree\nfour\n"}, {doc, 4, doc}, {doc, 99, doc},
		{"a\nb", 1, "b"}, {"a\n\n", 1, "\n"}, {"", 3, ""}, {doc, 0, ""},
	} {
		off, err := New(&memSource{data: []byte(c.doc)}, "", int64(len(c.doc))).LineStart(ctx, c.n)
		if err != nil || c.doc[off:] != c.want {
			t.Errorf("last %d of a %d-byte object starts at %d (%v)", c.n, len(c.doc), off, err)
		}
	}
}

func TestDecodedPagesForwardAndBack(t *testing.T) {
	doc := strings.Repeat("a line of the log\n", 30000)
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	_, _ = w.Write([]byte(doc))
	_ = w.Close()
	d := NewDecoded(func() (io.Reader, error) { return gzip.NewReader(&z) })
	p := New(d, "", -1)
	var got []byte
	pages := walk(t, p, false)
	for _, pg := range pages {
		got = append(got, pg.Data...)
	}
	if string(got) != doc || p.Size() != int64(len(doc)) {
		t.Errorf("decoded %d bytes, size %d, want %d", len(got), p.Size(), len(doc))
	}
	if _, err := p.Backward(ctx, pages[1].From); err != nil {
		t.Errorf("going back: %v", err)
	}
	d = NewDecoded(func() (io.Reader, error) { return strings.NewReader(doc), nil })
	d.max = chunkBytes
	if _, err := d.Range(ctx, chunkBytes, 10, ""); err == nil || !strings.Contains(err.Error(), "download") {
		t.Errorf("past the cap: %v", err)
	}
}

func TestFollow(t *testing.T) {
	src := &memSource{}
	src.put("one\ntwo\n")
	f := Follow(src, src.etag(), 8, []byte("one\ntwo\n"))
	poll := func() Update {
		t.Helper()
		u, err := f.Poll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if u := poll(); u.Data != nil || u.Restarted {
		t.Errorf("nothing new: %+v", u)
	}
	src.put("one\ntwo\nthree\n")
	if u := poll(); string(u.Data) != "three\n" || u.Restarted {
		t.Errorf("growth: %+v", u)
	}
	// Longer, but a different object.
	src.put("completely different, and longer\n")
	if u := poll(); !u.Restarted || string(u.Data) != "completely different, and longer\n" {
		t.Errorf("a longer replacement: %q %v", u.Data, u.Restarted)
	}
	src.put("short\n")
	if u := poll(); !u.Restarted || string(u.Data) != "short\n" {
		t.Errorf("a shorter one: %+v", u)
	}
	src.put("")
	if u := poll(); !u.Restarted || len(u.Data) != 0 {
		t.Errorf("emptied: %+v", u)
	}
	// Growth beyond one chunk arrives whole, in order.
	big := strings.Repeat("0123456789\n", 200000)
	src.put(big)
	var got strings.Builder
	for more := true; more; {
		u := poll()
		if u.Restarted {
			t.Fatal("growth from nothing taken for a replacement")
		}
		got.Write(u.Data)
		more = u.More
	}
	if got.String() != big {
		t.Errorf("followed %d of %d bytes", got.Len(), len(big))
	}
	// A viewer jumps to the end instead.
	f.Skip = true
	src.put(big + big)
	if u := poll(); !u.Restarted || len(u.Data) > restartBytes || !strings.HasPrefix(string(u.Data), "0123456789\n") {
		t.Errorf("skip: %d bytes, restarted %v", len(u.Data), u.Restarted)
	}
}

// Catching up with a version already asked about reads on without asking about
// it again, and notices when it is replaced half way.
func TestFollowAsksOnceForEachVersion(t *testing.T) {
	src := &memSource{}
	src.put("")
	f := Follow(src, src.etag(), 0, nil)
	src.put(strings.Repeat("x", 3*chunkBytes))
	for n := 0; ; n++ {
		u, err := f.Poll(ctx)
		if err != nil || u.Restarted || n > 5 {
			t.Fatalf("poll %d: %v, restarted %v", n, err, u.Restarted)
		}
		if !u.More {
			break
		}
	}
	if src.stats != 1 {
		t.Errorf("asked for the version %d times, want once", src.stats)
	}

	src.put(strings.Repeat("x", 6*chunkBytes))
	if u, err := f.Poll(ctx); err != nil || !u.More {
		t.Fatalf("%v, more %v", err, u.More)
	}
	src.put("another")
	if u, err := f.Poll(ctx); err != nil || u.Data != nil || u.More {
		t.Errorf("replaced half way: %+v, %v", u, err)
	}
	if u, err := f.Poll(ctx); err != nil || !u.Restarted || string(u.Data) != "another" {
		t.Errorf("the look after that: %+v, %v", u, err)
	}
}

// What LineStart read is there to be shown, without reading it again.
func TestBufferedIsWhatLineStartRead(t *testing.T) {
	src := &memSource{}
	src.put(strings.Repeat("0123456789\n", 60000)) // over two chunks
	size := int64(len(src.data))
	p := New(src, src.etag(), size)
	from, err := p.LineStart(ctx, 30000)
	if err != nil {
		t.Fatal(err)
	}
	reads := src.reads
	var got []byte
	for off := from; off < size; {
		b := p.Buffered(off)
		if b == nil {
			t.Fatalf("nothing kept at %d", off)
		}
		got, off = append(got, b...), off+int64(len(b))
	}
	if !bytes.Equal(got, src.data[from:]) || src.reads != reads {
		t.Errorf("%d bytes, %d more reads", len(got), src.reads-reads)
	}
	if p.Buffered(size) != nil || p.Buffered(0) != nil {
		t.Error("bytes past the end, or never read")
	}
}
