// Package imgterm shows images in a terminal.
//
// Two ways, because terminals differ more here than anywhere else:
//
//   - Half blocks. Every cell shows two pixels, the upper as the "▀" glyph's
//     foreground and the lower as its background, in 24-bit colour. Any
//     truecolor terminal can do it, tmux included, and it draws as ordinary
//     cells, so it lives inside the TUI like any other widget. Resolution is
//     what it costs: a 100×40 pane is a 100×80-pixel picture.
//   - A graphics protocol (Kitty, iTerm2 inline images, Sixel) at the
//     terminal's own resolution. Those write raw escape sequences the cell
//     model knows nothing about, so the TUI is suspended while one is shown.
//
// Nothing here touches the network or the TUI; it is bytes in, text out.
package imgterm

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif" // registered decoders
	_ "image/jpeg"
	_ "image/png"
	"path"
	"strings"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"
)

// MaxPixels caps what will be decoded. A decoded image is 4 bytes a pixel, so
// this is ~200 MiB: enough for a 50-megapixel photo, and a refusal for a
// decompression bomb (a tiny PNG declaring 100 000 × 100 000).
const MaxPixels = 50_000_000

// extensions are the formats the decoders above handle.
var extensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".webp": true, ".bmp": true,
}

// IsImageName reports whether a key's extension is a format this package
// decodes.
func IsImageName(key string) bool {
	return extensions[strings.ToLower(path.Ext(key))]
}

// IsImageType reports whether a Content-Type names a decodable format, for
// an object whose name says nothing.
func IsImageType(ctype string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(ctype, ";", 2)[0]))
	switch ct {
	case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp", "image/bmp", "image/x-ms-bmp":
		return true
	}
	return false
}

// Decode reads an image, refusing one whose declared size is over MaxPixels
// before any pixel is allocated. The result is always *image.RGBA (a GIF
// gives its first frame), which every renderer here reads directly.
func Decode(data []byte) (*image.RGBA, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("not an image this build can read: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, format, fmt.Errorf("%s declares no pixels (%d×%d)", format, cfg.Width, cfg.Height)
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return nil, format, fmt.Errorf("%s is %d×%d, over the %d-megapixel preview cap",
			format, cfg.Width, cfg.Height, MaxPixels/1_000_000)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, format, err
	}
	if rgba, ok := img.(*image.RGBA); ok && rgba.Rect.Min == (image.Point{}) {
		return rgba, format, nil
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Rect, img, b.Min, draw.Src)
	return out, format, nil
}

// FitSize is the largest w×h with the source's aspect ratio inside maxW×maxH,
// never enlarging (a 16×16 icon stays 16×16) and never below 1×1.
func FitSize(srcW, srcH, maxW, maxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 || maxW <= 0 || maxH <= 0 {
		return 0, 0
	}
	if srcW <= maxW && srcH <= maxH {
		return srcW, srcH
	}
	w, h := maxW, srcH*maxW/srcW
	if h > maxH {
		w, h = srcW*maxH/srcH, maxH
	}
	return max(w, 1), max(h, 1)
}

// Resize scales src to w×h with a box filter: every target pixel is the
// average of the source pixels it covers. Downscaling by 50× (a photo into a
// terminal pane) is the normal case here, and a point or bilinear sample at
// that ratio shimmers with aliasing; a box average does not.
func Resize(src *image.RGBA, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	if w <= 0 || h <= 0 || sw == 0 || sh == 0 {
		return dst
	}
	for y := 0; y < h; y++ {
		y0, y1 := y*sh/h, (y+1)*sh/h
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < w; x++ {
			x0, x1 := x*sw/w, (x+1)*sw/w
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, b, a, n uint64
			for sy := y0; sy < y1; sy++ {
				row := src.Pix[sy*src.Stride:]
				for sx := x0; sx < x1; sx++ {
					p := row[sx*4 : sx*4+4]
					r += uint64(p[0])
					g += uint64(p[1])
					b += uint64(p[2])
					a += uint64(p[3])
					n++
				}
			}
			o := dst.Pix[y*dst.Stride+x*4:]
			o[0], o[1], o[2], o[3] = uint8(r/n), uint8(g/n), uint8(b/n), uint8(a/n)
		}
	}
	return dst
}

// Background is what transparent pixels are composited onto: a mid grey
// reads as "nothing here" against both a dark and a light picture, where
// black would swallow a dark logo whole.
var Background = color.RGBA{0x40, 0x40, 0x40, 0xff}

// flatten composites one premultiplied RGBA pixel over Background.
func flatten(p []uint8) color.RGBA {
	a := uint32(p[3])
	if a == 0xff {
		return color.RGBA{p[0], p[1], p[2], 0xff}
	}
	inv := 0xff - a
	return color.RGBA{
		uint8(uint32(p[0]) + uint32(Background.R)*inv/0xff),
		uint8(uint32(p[1]) + uint32(Background.G)*inv/0xff),
		uint8(uint32(p[2]) + uint32(Background.B)*inv/0xff),
		0xff,
	}
}

// Cell is one half-block cell: Top is the "▀" foreground, Bottom its
// background.
type Cell struct {
	Top, Bottom color.RGBA
}

// HalfBlocks fits img into cols×rows cells (2×rows pixels tall) and returns
// the cells row by row. A cell is about twice as tall as it is wide, so one
// cell holding two stacked pixels keeps the picture's proportions.
func HalfBlocks(img *image.RGBA, cols, rows int) [][]Cell {
	w, h := FitSize(img.Rect.Dx(), img.Rect.Dy(), cols, rows*2)
	if w == 0 || h == 0 {
		return nil
	}
	small := Resize(img, w, h)
	out := make([][]Cell, (h+1)/2)
	for cy := range out {
		row := make([]Cell, w)
		for x := 0; x < w; x++ {
			top := flatten(small.Pix[(2*cy)*small.Stride+x*4:])
			bottom := Background
			if 2*cy+1 < h {
				bottom = flatten(small.Pix[(2*cy+1)*small.Stride+x*4:])
			}
			row[x] = Cell{Top: top, Bottom: bottom}
		}
		out[cy] = row
	}
	return out
}
