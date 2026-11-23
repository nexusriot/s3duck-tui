package imgterm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func pngOf(t *testing.T, w, h int, fill func(x, y int) color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, fill(x, y))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNamesAndTypes(t *testing.T) {
	for _, k := range []string{"a.png", "dir/B.JPG", "x.jpeg", "y.webp", "z.gif", "w.bmp"} {
		if !IsImageName(k) {
			t.Errorf("%s: want image", k)
		}
	}
	for _, k := range []string{"a.svg", "b.png.gz", "c", "tiff.tif"} {
		if IsImageName(k) {
			t.Errorf("%s: want not image", k)
		}
	}
	if !IsImageType("image/png; charset=binary") || IsImageType("image/svg+xml") || IsImageType("") {
		t.Error("IsImageType")
	}
}

func TestDecode(t *testing.T) {
	data := pngOf(t, 4, 2, func(x, y int) color.Color { return color.RGBA{uint8(x * 60), 0, 0, 255} })
	img, format, err := Decode(data)
	if err != nil || format != "png" {
		t.Fatalf("%v %q", err, format)
	}
	if img.Rect.Dx() != 4 || img.Rect.Dy() != 2 {
		t.Errorf("size %v", img.Rect)
	}
	// Not an image at all is image.ErrFormat, which the preview tells apart
	// from a broken one: the former falls back to the text preview.
	if _, _, err := Decode([]byte("not an image")); !errors.Is(err, image.ErrFormat) {
		t.Errorf("garbage: %v, want image.ErrFormat", err)
	}
	if _, _, err := Decode(data[:len(data)/2]); err == nil || errors.Is(err, image.ErrFormat) {
		t.Errorf("a truncated PNG: %v, want a decode error other than ErrFormat", err)
	}
}

func TestDecodeRefusesBombsBeforeAllocating(t *testing.T) {
	// A PNG header declaring 20 000 × 20 000 with no pixel data behind it:
	// DecodeConfig reads the header alone, so the refusal costs nothing.
	data := pngOf(t, 1, 1, func(int, int) color.Color { return color.Black })
	// IHDR width/height live at bytes 16..23.
	bomb := append([]byte(nil), data...)
	copy(bomb[16:24], []byte{0, 0, 0x4e, 0x20, 0, 0, 0x4e, 0x20})
	binary.BigEndian.PutUint32(bomb[29:33], crc32.ChecksumIEEE(bomb[12:29]))
	if _, _, err := Decode(bomb); err == nil || !strings.Contains(err.Error(), "megapixel") {
		t.Errorf("bomb: %v", err)
	}
}

func TestFitSize(t *testing.T) {
	cases := []struct{ sw, sh, mw, mh, w, h int }{
		{100, 50, 40, 40, 40, 20},
		{50, 100, 40, 40, 20, 40},
		{16, 16, 80, 40, 16, 16}, // never enlarged
		{1000, 1, 10, 10, 10, 1},
		{0, 10, 10, 10, 0, 0},
	}
	for _, c := range cases {
		w, h := FitSize(c.sw, c.sh, c.mw, c.mh)
		if w != c.w || h != c.h {
			t.Errorf("FitSize(%d,%d,%d,%d) = %d,%d want %d,%d", c.sw, c.sh, c.mw, c.mh, w, h, c.w, c.h)
		}
	}
}

func TestResizeAverages(t *testing.T) {
	// Alternating black/white columns average to grey, not to whichever
	// column a point sample happened to hit.
	src := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 4; x++ {
			v := uint8(0)
			if x%2 == 1 {
				v = 254
			}
			src.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	got := Resize(src, 2, 1)
	if p := got.RGBAAt(0, 0); p.R != 127 {
		t.Errorf("averaged to %v, want 127", p)
	}
}

func TestHalfBlocksStacksTwoPixelsPerCell(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 4))
	red, blue := color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}
	for x := 0; x < 2; x++ {
		img.Set(x, 0, red)
		img.Set(x, 1, blue)
		img.Set(x, 2, red)
		img.Set(x, 3, blue)
	}
	cells := HalfBlocks(img, 10, 10)
	if len(cells) != 2 || len(cells[0]) != 2 {
		t.Fatalf("grid %dx%d", len(cells), len(cells[0]))
	}
	if cells[0][0].Top != red || cells[0][0].Bottom != blue {
		t.Errorf("cell %+v", cells[0][0])
	}
	// Transparent pixels show the background, not black.
	clear := image.NewRGBA(image.Rect(0, 0, 1, 2))
	if c := HalfBlocks(clear, 1, 1); c[0][0].Top != Background {
		t.Errorf("transparent drawn as %v", c[0][0].Top)
	}
}

func TestDetect(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		env  func(string) string
		want Protocol
	}{
		{env("TERM", "xterm-kitty"), Kitty},
		{env("TERM", "xterm-ghostty"), Kitty},
		{env("TERM_PROGRAM", "iTerm.app"), ITerm},
		{env("TERM", "foot"), Sixel},
		{env("TERM", "xterm-256color"), None},
		{env("TERM", "xterm-kitty", "TMUX", "/tmp/x"), None},
		{env("TERM", "xterm-256color", EnvProtocol, "sixel"), Sixel},
		{env("TERM", "xterm-kitty", EnvProtocol, "none"), None},
	}
	for i, c := range cases {
		got, err := Detect(c.env)
		if err != nil || got != c.want {
			t.Errorf("case %d: %q %v, want %q", i, got, err, c.want)
		}
	}
	if _, err := Detect(env(EnvProtocol, "hologram")); err == nil {
		t.Error("unknown override accepted")
	}
}

func TestEncoders(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	k, err := Encode(Kitty, img, 20, 10, 10, 20)
	if err != nil || !strings.HasPrefix(k, "\x1b_Ga=T,f=100,q=2,c=4,r=1,m=0;") || !strings.HasSuffix(k, "\x1b\\") {
		t.Errorf("kitty: %v %.60q", err, k)
	}
	it, err := Encode(ITerm, img, 20, 10, 0, 0)
	if err != nil || !strings.HasPrefix(it, "\x1b]1337;File=inline=1;") || !strings.HasSuffix(it, "\a") {
		t.Errorf("iterm: %v %.60q", err, it)
	}
	sx, err := Encode(Sixel, img, 20, 10, 10, 20)
	if err != nil || !strings.HasPrefix(sx, "\x1bP0;1;0q\"1;1;40;20") || !strings.HasSuffix(sx, "-\x1b\\") {
		t.Errorf("sixel: %v %.60q", err, sx)
	}
	// 20 rows of white in one colour: four bands, each one run-length pass.
	if n := strings.Count(sx, "!40~"); n != 3 {
		t.Errorf("sixel: %d full bands, want 3 (the 4th is two rows)", n)
	}
	if _, err := Encode(None, img, 20, 10, 0, 0); err == nil {
		t.Error("None encoded")
	}
}

func TestKittyChunks(t *testing.T) {
	// Noise compresses badly, so the PNG spans several 4 KiB chunks.
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 7919 % 251)
	}
	k, err := kitty(img, 10, 5)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(k, "\x1b_G") < 2 || !strings.Contains(k, "\x1b_Gm=0;") {
		t.Errorf("want several chunks ending in m=0, got %d", strings.Count(k, "\x1b_G"))
	}
}
