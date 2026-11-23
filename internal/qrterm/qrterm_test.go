package qrterm

import (
	"strings"
	"testing"
	"unicode/utf8"

	"rsc.io/qr"
)

func TestRenderShape(t *testing.T) {
	g, err := Render("https://example.com/bucket/key?X-Amz-Signature=abc")
	if err != nil {
		t.Fatal(err)
	}
	full := g.Modules + 2*QuietZone
	if g.Width != full {
		t.Errorf("width %d, want %d", g.Width, full)
	}
	if g.Height != (full+1)/2 || len(g.Lines) != g.Height {
		t.Errorf("height %d (%d lines), want %d", g.Height, len(g.Lines), (full+1)/2)
	}
	for i, l := range g.Lines {
		if n := utf8.RuneCountInString(l); n != g.Width {
			t.Errorf("line %d is %d cells, want %d", i, n, g.Width)
		}
	}
	// The quiet zone is light: the first line is blank.
	if strings.TrimSpace(g.Lines[0]) != "" {
		t.Errorf("first line not blank: %q", g.Lines[0])
	}
}

// Decoding the drawing back module by module must give the encoder's bitmap,
// which is what a camera reads.
func TestRenderRoundTrip(t *testing.T) {
	text := "s3duck"
	code, err := Encode(text)
	if err != nil {
		t.Fatal(err)
	}
	g := draw(code.Size, code.Black)
	at := func(x, y int) bool {
		r := []rune(g.Lines[y/2])[x]
		if y%2 == 0 {
			return r == '█' || r == '▀'
		}
		return r == '█' || r == '▄'
	}
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if at(x+QuietZone, y+QuietZone) != code.Black(x, y) {
				t.Fatalf("module (%d,%d) differs", x, y)
			}
		}
	}
}

func TestEncodePrefersMediumWhenFree(t *testing.T) {
	code, err := Encode("hi")
	if err != nil {
		t.Fatal(err)
	}
	low, _ := qr.Encode("hi", qr.L)
	if code.Size != low.Size {
		t.Errorf("size %d, want the low-level size %d", code.Size, low.Size)
	}
}

func TestEncodeLongLink(t *testing.T) {
	// A presigned link with an SSO session token runs to well over 1 KB.
	if _, err := Render("https://b.s3.amazonaws.com/k?" + strings.Repeat("x", 1600)); err != nil {
		t.Fatalf("1.6 KB link: %v", err)
	}
	if _, err := Render(strings.Repeat("x", 5000)); err == nil {
		t.Error("5 KB: want an error, the largest symbol holds under 3 KB")
	}
	if _, err := Render(""); err == nil {
		t.Error("empty: want an error")
	}
}

func TestOutputsWrapEachLine(t *testing.T) {
	g := Grid{Lines: []string{"█▀", "▄ "}, Width: 2, Height: 2}
	if got := g.ANSI(); strings.Count(got, "\x1b[0m\n") != 2 {
		t.Errorf("ANSI: %q", got)
	}
	if got := g.Tview(); got != "[#000000:#ffffff]█▀[-:-]\n[#000000:#ffffff]▄ [-:-]" {
		t.Errorf("Tview: %q", got)
	}
}
