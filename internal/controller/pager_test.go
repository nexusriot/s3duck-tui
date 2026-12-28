package controller

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/pager"
)

func TestRenderPage(t *testing.T) {
	page := func(s string) pager.Page {
		return pager.Page{From: 0x10000, To: 0x10000 + int64(len(s)), Data: []byte(s)}
	}
	for _, c := range []struct {
		name, key, data, want, label string
		binary                       bool
	}{
		{"a tag in the text", "a.txt", "x [red] y\n", "x [red[] y", "text", false},
		{"rows of a table", "a.csv", "1,alpha\n22,beta\n", "alpha", "CSV", false},
		{"JSON lines", "a.jsonl", "{\"a\":1}\n{\"a\":2}\n", "{\"a\":1}\n{\"a\":2}", "text", false},
		{"the middle of a document", "a.json", "{\"deep\": [\n  1,\n", "{\"deep\": [\n  1,", "text", false},
		{"bytes at their offset", "a.bin", "\x00\x01abc", "00010000  00 01 61", "hexdump", true},
	} {
		out := renderPage(c.key, "", page(c.data), c.binary)
		if !strings.Contains(out.body, c.want) || !strings.Contains(out.label, c.label) {
			t.Errorf("%s: %q (%s)", c.name, out.body, out.label)
		}
	}
	cut := page("part of a line")
	cut.Cut = true
	if out := renderPage("a.csv", "", cut, false); !strings.Contains(out.label, "longer line") {
		t.Errorf("label %q", out.label)
	}
	if got := pageTitle("k[red]", pager.Page{From: 65536, To: 131072}, 1<<20, false, "text"); got != " k[red[] — bytes 65,536–131,072 of 1.0 MiB (text) " {
		t.Errorf("title %q", got)
	}
}

func TestPageSearch(t *testing.T) {
	hits := matchLines("ERROR one\nfine\nan error\nfine\nError", "error")
	if !reflect.DeepEqual(hits, []int{0, 2, 4}) {
		t.Fatalf("hits %v", hits)
	}
	for _, c := range []struct {
		row     int
		forward bool
		want    int
	}{{0, true, 1}, {3, true, 2}, {4, true, 0}, {4, false, 1}, {0, false, 2}} {
		if got := nextHit(hits, c.row, c.forward); got != c.want {
			t.Errorf("from %d, forward %v: hit %d, want %d", c.row, c.forward, got, c.want)
		}
	}
}

func TestSortKeyAt(t *testing.T) {
	cols := planColumns(120)
	caption := listHeader(cols)
	for word, want := range map[string]sortKey{"NAME": sortName, "SIZE": sortSize, "MODIFIED": sortDate} {
		if got, ok := sortKeyAt(caption, strings.Index(caption, word)); !ok || got != want {
			t.Errorf("a click on %s sorts by %v (%v)", word, got, ok)
		}
	}
	if _, ok := sortKeyAt(caption, strings.Index(caption, "CLASS")); ok {
		t.Error("CLASS does not sort")
	}
}

func TestDoubleClicks(t *testing.T) {
	var k clicks
	t0 := time.Now()
	const c, d = tview.MouseLeftClick, tview.MouseLeftDoubleClick
	for i, s := range []struct {
		x, y, ms int
		want     tview.MouseAction
	}{
		{5, 5, 0, c}, {5, 9, 100, c}, {5, 9, 200, d}, {5, 9, 300, c}, {5, 9, 1000, c}, {6, 9, 1100, d},
	} {
		if got := k.click(s.x, s.y, t0.Add(time.Duration(s.ms)*time.Millisecond)); got != s.want {
			t.Errorf("click %d: %v, want %v", i, got, s.want)
		}
	}
}
