package controller

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"github.com/nexusriot/s3duck-tui/internal/imgterm"
	"github.com/nexusriot/s3duck-tui/internal/qrterm"
	"github.com/nexusriot/s3duck-tui/internal/ui/widgets"
)

func TestQRFit(t *testing.T) {
	g := qrterm.Grid{Width: 40, Height: 20}
	if !qrFit(g, 42, 23) {
		t.Error("exact fit refused")
	}
	if qrFit(g, 41, 23) || qrFit(g, 42, 22) {
		t.Error("overflow accepted")
	}
	if !qrFit(g, 0, 0) {
		t.Error("unknown size (before the first draw) should try")
	}
}

// The refusal names terminal sizes, and a terminal of the size it asks for
// is enough: it used to name the content area, so a window enlarged to the
// size given still fell short by the frame's chrome.
func TestQRTooBigNamesTheTerminalSize(t *testing.T) {
	g := qrterm.Grid{Width: 65, Height: 33}
	cw, ch := widgets.Chrome()
	msg := qrTooBig(g, 68, 18)
	var needW, needH, haveW, haveH int
	if _, err := fmt.Sscanf(msg, "the code needs a terminal of at least %d×%d and this one is %d×%d", &needW, &needH, &haveW, &haveH); err != nil {
		t.Fatalf("%q: %v", msg, err)
	}
	if haveW != 68+cw || haveH != 18+ch {
		t.Errorf("this terminal reported as %d×%d, want %d×%d", haveW, haveH, 68+cw, 18+ch)
	}
	if !qrFit(g, needW-cw, needH-ch) {
		t.Errorf("a %d×%d terminal, as asked for, still does not fit the code", needW, needH)
	}
	if qrFit(g, needW-cw-1, needH-ch) || qrFit(g, needW-cw, needH-ch-1) {
		t.Errorf("%d×%d is more than the code needs", needW, needH)
	}
}

func TestLinkResultText(t *testing.T) {
	if got := linkResultText("copied", "https://x", nil); got != "copied" {
		t.Errorf("%q", got)
	}
	got := linkResultText("copied", "https://x", errors.New("no xclip"))
	if !strings.Contains(got, "no xclip") || !strings.Contains(got, "https://x") {
		t.Errorf("clipboard failure must show the link: %q", got)
	}
}

func TestNewObjectKeyProblem(t *testing.T) {
	for _, ok := range []string{"notes.md", "dir/notes.md", " spaced "} {
		if p := newObjectKeyProblem(ok); p != "" {
			t.Errorf("%q: %s", ok, p)
		}
	}
	for _, bad := range []string{"", "   ", "dir/"} {
		if newObjectKeyProblem(bad) == "" {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestImageDetectionAndCap(t *testing.T) {
	if !isImageObject("a.PNG", "") || !isImageObject("thumb", "image/jpeg") || isImageObject("a.txt", "text/plain") {
		t.Error("isImageObject")
	}
	small, big := int64(1<<20), int64(imagePreviewMax+1)
	if imageTooLarge(&small) != "" || imageTooLarge(nil) != "" {
		t.Error("small or unknown size refused")
	}
	if imageTooLarge(&big) == "" {
		t.Error("oversized image accepted")
	}
	if f := imageFooter(imgterm.None); strings.Contains(f, "full resolution") {
		t.Errorf("f offered with no protocol: %q", f)
	}
	if f := imageFooter(imgterm.Kitty); !strings.Contains(f, "kitty") {
		t.Errorf("%q", f)
	}
}

// The image box draws half blocks in RGB, centred, refitting on resize.
func TestImageBoxDraws(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	defer sim.Fini()
	sim.SetSize(20, 10)
	box := newImageBox(img)
	box.SetRect(0, 0, 20, 10)
	box.Draw(sim)
	// 4×4 pixels → 4 cells wide, 2 tall, centred in 20×10.
	r, _, st, _ := sim.GetContent(8, 4)
	fg, bg, _ := st.Decompose()
	if r != '▀' || fg != tcell.NewRGBColor(255, 0, 0) || bg != tcell.NewRGBColor(255, 0, 0) {
		t.Errorf("centre cell %q %v/%v", r, fg, bg)
	}
	if r, _, _, _ := sim.GetContent(0, 0); r == '▀' {
		t.Error("drew outside the centred area")
	}
}

// The QR overlay shows the code only while all of it fits, and a notice
// while it does not — both ways, as the terminal is resized.
func TestQRViewNeverShowsACutCode(t *testing.T) {
	g, err := qrterm.Render("https://example.com/a/fairly/long/presigned/link?X-Amz-Signature=abc")
	if err != nil {
		t.Fatal(err)
	}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	v := newQRView(g)
	v.SetBorder(true)

	draw := func(w, h int) string {
		screen.SetSize(w, h)
		v.SetRect(0, 0, w, h)
		v.Draw(screen)
		return v.GetText(true)
	}
	for _, c := range []struct {
		w, h int
		code bool
	}{
		{g.Width + 2, g.Height + 3, true},
		{g.Width + 1, g.Height + 3, false},
		{g.Width + 2, g.Height + 2, false},
		{g.Width + 10, g.Height + 10, true},
	} {
		text := draw(c.w, c.h)
		hasCode := strings.Contains(text, g.Lines[0])
		if hasCode != c.code || strings.Contains(text, "too small") == c.code {
			t.Errorf("in %d×%d: code shown %v, want %v:\n%s", c.w, c.h, hasCode, c.code, text)
		}
	}
}
