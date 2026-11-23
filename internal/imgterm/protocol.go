package imgterm

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"strings"
)

// Protocol is a terminal graphics protocol for full-resolution display.
type Protocol string

const (
	// None: no protocol known to work here; half blocks only.
	None Protocol = ""
	// Kitty is the kitty graphics protocol (kitty, Ghostty, WezTerm, Konsole).
	Kitty Protocol = "kitty"
	// ITerm is iTerm2's inline images (iTerm2, WezTerm, mintty).
	ITerm Protocol = "iterm"
	// Sixel is DEC sixel graphics (foot, mlterm, xterm -ti vt340, Windows
	// Terminal, Konsole).
	Sixel Protocol = "sixel"
)

// EnvProtocol is the variable that names the protocol outright, for the
// terminals detection cannot recognise (or gets wrong, as through tmux).
const EnvProtocol = "S3DUCK_IMAGE_PROTOCOL"

// Detect picks a protocol from the environment. Detection is by what the
// terminal announces about itself, which is all a program can learn without
// a round-trip query — and a query is not possible while the TUI owns the
// input. Under tmux or screen it answers None: both swallow graphics unless
// configured for passthrough, and a half-block picture beats a blank screen.
// S3DUCK_IMAGE_PROTOCOL (kitty | iterm | sixel | none) overrides all of it.
func Detect(getenv func(string) string) (Protocol, error) {
	if v := strings.ToLower(strings.TrimSpace(getenv(EnvProtocol))); v != "" {
		switch v {
		case "kitty":
			return Kitty, nil
		case "iterm", "iterm2":
			return ITerm, nil
		case "sixel":
			return Sixel, nil
		case "none", "blocks", "off":
			return None, nil
		}
		return None, fmt.Errorf("%s=%q: use kitty, iterm, sixel or none", EnvProtocol, v)
	}
	if getenv("TMUX") != "" || strings.HasPrefix(getenv("TERM"), "screen") {
		return None, nil
	}
	term := getenv("TERM")
	prog := getenv("TERM_PROGRAM")
	switch {
	case getenv("KITTY_WINDOW_ID") != "" || term == "xterm-kitty":
		return Kitty, nil
	case term == "xterm-ghostty" || prog == "ghostty":
		return Kitty, nil
	case prog == "WezTerm":
		return Kitty, nil
	case prog == "iTerm.app" || getenv("LC_TERMINAL") == "iTerm2":
		return ITerm, nil
	case getenv("KONSOLE_VERSION") != "":
		return Kitty, nil
	case strings.HasPrefix(term, "foot") || strings.HasPrefix(term, "mlterm") || getenv("WT_SESSION") != "":
		return Sixel, nil
	}
	return None, nil
}

// Encode renders img for p, scaled into at most cols×rows cells. cellW and
// cellH are a cell's size in pixels when known (0 for unknown, which assumes
// 10×20); Kitty and iTerm2 are told the cell box and scale themselves, and
// only Sixel, which is pixels and nothing else, needs the pixel size.
func Encode(p Protocol, img *image.RGBA, cols, rows, cellW, cellH int) (string, error) {
	if cellW <= 0 || cellH <= 0 {
		cellW, cellH = 10, 20
	}
	// The cell box that keeps the picture's proportions.
	pw, ph := FitSize(img.Rect.Dx(), img.Rect.Dy(), cols*cellW, rows*cellH)
	if pw == 0 || ph == 0 {
		return "", fmt.Errorf("no room to draw in (%d×%d cells)", cols, rows)
	}
	c := max((pw+cellW-1)/cellW, 1)
	r := max((ph+cellH-1)/cellH, 1)
	switch p {
	case Kitty:
		return kitty(img, c, r)
	case ITerm:
		return iterm(img, c, r)
	case Sixel:
		return sixel(Resize(img, pw, ph)), nil
	}
	return "", fmt.Errorf("no graphics protocol for this terminal")
}

// Clear removes what Encode drew, where the protocol keeps images apart from
// the text (kitty); the others are scrolled away with the screen.
func Clear(p Protocol) string {
	if p == Kitty {
		return "\x1b_Ga=d,d=A\x1b\\"
	}
	return ""
}

func pngBase64(img *image.RGBA) (string, error) {
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// kitty transmits a PNG and places it in a c×r cell box (a=T, f=100), in
// the 4 096-byte chunks the protocol requires, with q=2 so the terminal does
// not answer on stdin.
func kitty(img *image.RGBA, c, r int) (string, error) {
	data, err := pngBase64(img)
	if err != nil {
		return "", err
	}
	const chunk = 4096
	var b strings.Builder
	for i := 0; i < len(data); i += chunk {
		end := min(i+chunk, len(data))
		more := 0
		if end < len(data) {
			more = 1
		}
		if i == 0 {
			fmt.Fprintf(&b, "\x1b_Ga=T,f=100,q=2,c=%d,r=%d,m=%d;", c, r, more)
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d;", more)
		}
		b.WriteString(data[i:end])
		b.WriteString("\x1b\\")
	}
	return b.String(), nil
}

// iterm writes an OSC 1337 inline image sized in cells.
func iterm(img *image.RGBA, c, r int) (string, error) {
	data, err := pngBase64(img)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("\x1b]1337;File=inline=1;size=%d;width=%d;height=%d;preserveAspectRatio=1:%s\a",
		base64.StdEncoding.DecodedLen(len(data)), c, r, data), nil
}

// sixel encodes img with a fixed 6×6×6 colour cube (216 registers, which
// every sixel terminal offers). No dithering: a preview, not a print. Each
// band is six pixel rows; per colour present in a band, one pass of sixel
// characters, with "$" returning to the band's start and "-" moving down.
func sixel(img *image.RGBA) string {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	level := func(v uint8) int { return (int(v)*5 + 127) / 255 }
	var b strings.Builder
	// DCS, aspect 1:1 (P1=0 + raster attributes), background left as is.
	fmt.Fprintf(&b, "\x1bP0;1;0q\"1;1;%d;%d", w, h)
	for i := 0; i < 216; i++ {
		r, g, bl := i/36, (i/6)%6, i%6
		fmt.Fprintf(&b, "#%d;2;%d;%d;%d", i, r*20, g*20, bl*20)
	}
	idx := make([]int, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := flatten(img.Pix[y*img.Stride+x*4:])
			idx[y*w+x] = level(p.R)*36 + level(p.G)*6 + level(p.B)
		}
	}
	for top := 0; top < h; top += 6 {
		used := map[int]bool{}
		order := []int{}
		for y := top; y < min(top+6, h); y++ {
			for x := 0; x < w; x++ {
				if c := idx[y*w+x]; !used[c] {
					used[c] = true
					order = append(order, c)
				}
			}
		}
		for n, c := range order {
			fmt.Fprintf(&b, "#%d", c)
			// Run-length encode the band's sixels in this colour.
			prev, run := byte(0), 0
			flush := func() {
				switch {
				case run == 0:
				case run > 3:
					fmt.Fprintf(&b, "!%d%c", run, prev)
				default:
					b.WriteString(strings.Repeat(string(prev), run))
				}
			}
			for x := 0; x < w; x++ {
				var bits byte
				for k := 0; k < 6 && top+k < h; k++ {
					if idx[(top+k)*w+x] == c {
						bits |= 1 << k
					}
				}
				ch := bits + 63
				if ch == prev {
					run++
					continue
				}
				flush()
				prev, run = ch, 1
			}
			flush()
			if n < len(order)-1 {
				b.WriteByte('$')
			}
		}
		b.WriteByte('-')
	}
	b.WriteString("\x1b\\")
	return b.String()
}
