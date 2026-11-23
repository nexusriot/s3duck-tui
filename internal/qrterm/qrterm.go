// Package qrterm draws a QR code with text characters, so a link can go from
// the terminal to a phone camera without a clipboard (which an SSH session
// usually has no way to reach).
//
// Each character cell carries two QR modules stacked vertically, drawn with
// the half-block glyphs: a cell is roughly twice as tall as it is wide, so the
// code comes out square. The glyphs are meant to be drawn dark on light —
// scanners expect dark modules on a light ground, and a terminal's own
// background is often dark, so the caller paints the colours explicitly.
package qrterm

import (
	"fmt"
	"strings"

	"rsc.io/qr"
)

// QuietZone is the light border kept around the code, in modules. The
// standard asks for 4; 2 is what fits a long presigned link on an ordinary
// terminal, and every phone scanner tried reads it.
const QuietZone = 2

// Grid is a rendered code: Lines are Width cells wide and there are Height
// of them. Every line holds only spaces and block glyphs, so it needs no
// escaping in tview markup.
type Grid struct {
	Lines  []string
	Width  int
	Height int
	// Modules is the QR symbol's side in modules, without the quiet zone.
	Modules int
}

// Encode builds the smallest code that holds text. Medium error correction
// is used when it fits in the same symbol size as Low (it costs nothing
// then); otherwise Low, which is what keeps a 1 500-character SSO link
// scannable at all.
func Encode(text string) (*qr.Code, error) {
	if text == "" {
		return nil, fmt.Errorf("nothing to encode")
	}
	low, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, fmt.Errorf("too long for a QR code (%d bytes): %w", len(text), err)
	}
	if med, err := qr.Encode(text, qr.M); err == nil && med.Size == low.Size {
		return med, nil
	}
	return low, nil
}

// Render draws text as a QR code.
func Render(text string) (Grid, error) {
	code, err := Encode(text)
	if err != nil {
		return Grid{}, err
	}
	return draw(code.Size, code.Black), nil
}

// draw lays out a size×size symbol (black reports a dark module) with the
// quiet zone, two module rows per line. "█" is dark over dark, "▀" dark over
// light, "▄" light over dark and " " light over light, with dark as the
// foreground colour.
func draw(size int, black func(x, y int) bool) Grid {
	full := size + 2*QuietZone
	dark := func(x, y int) bool {
		return black(x-QuietZone, y-QuietZone) // out-of-range reads are light
	}
	var lines []string
	for y := 0; y < full; y += 2 {
		var b strings.Builder
		for x := 0; x < full; x++ {
			top := dark(x, y)
			bottom := y+1 < full && dark(x, y+1)
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteByte(' ')
			}
		}
		lines = append(lines, b.String())
	}
	return Grid{Lines: lines, Width: full, Height: len(lines), Modules: size}
}

// ANSI renders the grid for a plain terminal (the headless "presign --qr"):
// black on white per line, reset at each end so a wrapped or resized
// terminal does not smear the colours past the code.
func (g Grid) ANSI() string {
	var b strings.Builder
	for _, l := range g.Lines {
		b.WriteString("\x1b[30;107m")
		b.WriteString(l)
		b.WriteString("\x1b[0m\n")
	}
	return b.String()
}

// Tview renders the grid with tview colour tags, black on white. The colours
// are written as RGB on purpose: a theme remaps the named colours ("black",
// "white"), and a light theme would otherwise invert the code.
func (g Grid) Tview() string {
	var b strings.Builder
	for i, l := range g.Lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("[#000000:#ffffff]")
		b.WriteString(l)
		b.WriteString("[-:-]")
	}
	return b.String()
}
