//go:build e2e

package e2e

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusriot/s3duck-tui/internal/qrterm"
)

// scriptEditor writes an $EDITOR that replaces its file argument with body
// (or leaves it empty when body is ""), and logs each file it was given.
func scriptEditor(t *testing.T, h *home, body string) (editor, logPath string) {
	t.Helper()
	logPath = filepath.Join(h.dir, "editor.log")
	script := "#!/bin/sh\necho \"$1\" >> '" + logPath + "'\n"
	if body != "" {
		script += "printf '%s' '" + body + "' > \"$1\"\n"
	}
	editor = filepath.Join(h.dir, "fake-editor.sh")
	if err := os.WriteFile(editor, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return editor, logPath
}

// n asks for a key, opens $EDITOR on an empty file named like it, and
// uploads what was written. A key that exists is refused before the editor
// runs, and an empty file creates nothing.
func TestNewObjectFromEditor(t *testing.T) {
	s := newStore(t)
	s.put("notes/old.md", "old")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, "notes/"))
	editor, logPath := scriptEditor(t, h, "# written in the editor")

	u := startTUIWith(t, h, []string{"EDITOR=" + editor})
	u.openProfile(s.name, "notes/")
	u.waitFor("old.md")

	u.typeText("n")
	u.waitFor("New object in $EDITOR", "notes/")
	u.typeText("fresh.md")
	u.press("Tab", "Enter") // Open editor
	u.waitFor("Created notes/fresh.md")
	s.expect("notes/", map[string]string{
		"notes/old.md":   "old",
		"notes/fresh.md": "# written in the editor",
	})
	if log, _ := readFile(t, logPath); !strings.HasSuffix(strings.TrimSpace(log), ".md") {
		t.Errorf("the editor's file does not carry the key's extension: %q", log)
	}
	u.press("Enter") // dismiss the report

	// An existing key: refused, and the editor never runs.
	before, _ := readFile(t, logPath)
	u.typeText("n")
	u.waitFor("New object in $EDITOR")
	u.typeText("old.md")
	u.press("Tab", "Enter")
	u.waitFor("already exists")
	if after, _ := readFile(t, logPath); after != before {
		t.Error("the editor ran for a key that exists")
	}
	if got, _ := s.get("notes/old.md"); got != "old" {
		t.Errorf("notes/old.md = %q", got)
	}
}

// Saving nothing creates nothing.
func TestNewObjectEmptyCreatesNothing(t *testing.T) {
	s := newStore(t)
	s.put("d/keep.txt", "k")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, "d/"))
	editor, _ := scriptEditor(t, h, "")

	u := startTUIWith(t, h, []string{"EDITOR=" + editor})
	u.openProfile(s.name, "d/")
	u.waitFor("keep.txt")
	u.typeText("n")
	u.waitFor("New object in $EDITOR")
	u.typeText("void.txt")
	u.press("Tab", "Enter")
	u.waitFor("no object created")
	s.expect("d/", map[string]string{"d/keep.txt": "k"})
}

// waitForQR waits until link's whole QR code is on screen: after a resize
// the terminal repaints over several frames, and one check can land between.
func (u *tui) waitForQR(link string) {
	u.t.Helper()
	g, err := qrterm.Render(link)
	if err != nil {
		u.t.Fatal(err)
	}
	u.waitUntil("the link's QR code", func(s string) bool {
		for _, line := range g.Lines {
			if !strings.Contains(s, line) {
				return false
			}
		}
		return true
	})
}

// Ctrl+W's result offers the link as a QR code, which encodes that link.
func TestShareLinkAsQRCode(t *testing.T) {
	s := newStore(t)
	s.put("doc.txt", "shared body")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))

	u := startTUIWith(t, h, noClipboard)
	u.openProfile(s.name, "")
	u.waitFor("doc.txt")
	u.highlight("doc.txt")
	u.press("C-w")
	u.waitFor("Presigned link expiry for")
	u.press("Enter")
	screen := u.waitFor("Clipboard unavailable", "X-Amz-", "QR code")
	link := linkAfter(t, screen, "Clipboard unavailable")

	u.press("Right", "Enter") // QR code
	u.waitForQR(link)
	u.typeText("q")
	u.waitGone("Esc / Enter / q closes")
}

// The upload link's q draws its QR code too.
func TestUploadLinkQRCode(t *testing.T) {
	s := newStore(t)
	s.put("inbox/readme.txt", "r")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, "inbox/"))

	u := startTUIWith(t, h, noClipboard)
	u.openProfile(s.name, "inbox/")
	u.waitFor("readme.txt")
	u.typeText(",")
	u.typeText("p")
	u.waitFor("Presigned upload link", "Object key")
	u.press("C-u")
	u.typeText("inbox/x.txt")
	u.press("Tab", "Tab", "Enter")
	screen := u.waitFor("Upload with:", "q: QR code")
	link := linkFromScreen(t, screen)
	u.typeText("q")
	u.waitForQR(link)

	// The code is the working link: a PUT through it lands.
	req, _ := http.NewRequest(http.MethodPut, link, strings.NewReader("by qr"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT: %v %v", resp, err)
	}
	resp.Body.Close()
	if got, _ := s.get("inbox/x.txt"); got != "by qr" {
		t.Errorf("inbox/x.txt = %q", got)
	}
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= w/2 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// P on a picture draws it in half blocks, titled with its format and size;
// a file that only claims to be one falls back to the text preview.
func TestImagePreview(t *testing.T) {
	s := newStore(t)
	s.put("img/duck.png", string(pngBytes(t, 64, 32)))
	s.put("img/fake.png", "this is not a png")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, "img/"))

	u := startTUIWith(t, h, []string{"S3DUCK_IMAGE_PROTOCOL=none"})
	u.openProfile(s.name, "img/")
	u.waitFor("duck.png")
	u.highlight("img/duck.png")
	u.typeText("P")
	screen := u.waitFor("duck.png — png 64×32", "Esc/q", "▀")
	if strings.Contains(screen, "full resolution") {
		t.Errorf("f is offered with no graphics protocol:\n%s", screen)
	}
	u.typeText("q")
	u.waitGone("png 64×32")

	u.highlight("img/fake.png")
	u.typeText("P")
	screen = u.waitFor("this is not a png", "text —")
	if strings.Contains(screen, "Preview failed") {
		t.Errorf("a mislabelled file was refused rather than shown:\n%s", screen)
	}
}

// --theme changes what is drawn; an unknown theme stops the launch.
func TestThemes(t *testing.T) {
	s := newStore(t)
	s.put("a.txt", "a")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))

	colours := func(args ...string) string {
		u := startTUIWith(t, h, []string{"COLORTERM=truecolor"}, args...)
		u.openProfile(s.name, "")
		u.waitFor("a.txt")
		return u.tmux("capture-pane", "-e", "-p", "-t", "e2e")
	}
	def := colours()
	light := colours("--theme", "light")
	if def == light {
		t.Error("--theme light drew exactly what the default theme draws")
	}

	out, err := exec.Command(binPath, "--theme", "neon").CombinedOutput()
	var ee *exec.ExitError
	if !errAs(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(string(out), "neon") {
		t.Errorf("--theme neon: %v\n%s", err, out)
	}
}

func errAs(err error, target **exec.ExitError) bool {
	e, ok := err.(*exec.ExitError)
	if ok {
		*target = e
	}
	return ok
}

// headless runs one subcommand of the binary with h as HOME.
func headless(t *testing.T, h *home, stdin io.Reader, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Env = append(os.Environ(), "HOME="+h.dir, "XDG_STATE_HOME="+h.stateDir())
	cmd.Stdin = stdin
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return o.String(), e.String(), code
}

// The headless commands against a real server: a round trip through every
// direction of cp, ls, cat, presign and rm, with the profile the TUI uses.
func TestHeadlessCommands(t *testing.T) {
	s := newStore(t)
	s.put("seed/one.txt", "one")
	h := newHome(t)
	h.writeProfiles(h.profile("", ""))
	b := "s3://" + s.name

	local := h.file("up/tree/a.txt", "alpha")
	h.file("up/tree/sub/b.txt", "beta")

	check := func(want int, args ...string) (string, string) {
		t.Helper()
		out, errOut, code := headless(t, h, nil, args...)
		if code != want {
			t.Fatalf("%v: exit %d, want %d\nstdout: %s\nstderr: %s", args, code, want, out, errOut)
		}
		return out, errOut
	}

	check(0, "cp", local, b+"/single/")
	check(0, "cp", "-r", filepath.Dir(local), b+"/tree/")
	if _, _, code := headless(t, h, strings.NewReader("piped"), "cp", "-", b+"/piped.txt"); code != 0 {
		t.Fatalf("cp from stdin: exit %d", code)
	}
	check(0, "cp", b+"/seed/one.txt", b+"/copied/one.txt")
	s.expect("", map[string]string{
		"seed/one.txt":   "one",
		"single/a.txt":   "alpha",
		"tree/a.txt":     "alpha",
		"tree/sub/b.txt": "beta",
		"piped.txt":      "piped",
		"copied/one.txt": "one",
	})

	if out, _ := check(0, "ls", b+"/tree/"); !strings.Contains(out, "PRE sub/") || !strings.Contains(out, "5 a.txt") {
		t.Errorf("ls: %q", out)
	}
	if out, _ := check(0, "ls", "-r", b+"/tree/"); !strings.Contains(out, "tree/sub/b.txt") {
		t.Errorf("ls -r: %q", out)
	}
	if _, errOut := check(1, "ls", b+"/absent/"); !strings.Contains(errOut, "nothing at") {
		t.Errorf("ls of nothing: %q", errOut)
	}
	if out, _ := check(0, "cat", b+"/tree/sub/b.txt"); out != "beta" {
		t.Errorf("cat: %q", out)
	}
	if _, errOut := check(1, "cat", b+"/absent.txt"); !strings.Contains(errOut, "no such object") || strings.Contains(errOut, "RequestID") {
		t.Errorf("cat of a missing key: %q", errOut)
	}

	dl := filepath.Join(h.dir, "dl")
	check(0, "cp", "-r", b+"/tree/", dl)
	if got, _ := readFile(t, filepath.Join(dl, "sub", "b.txt")); got != "beta" {
		t.Errorf("downloaded sub/b.txt = %q", got)
	}

	link, _ := check(0, "presign", "--expires", "15m", b+"/tree/a.txt")
	resp, err := http.Get(strings.TrimSpace(link))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "alpha" || !strings.Contains(link, "X-Amz-Expires=900") {
		t.Errorf("presigned GET: %s %q", resp.Status, body)
	}

	check(0, "rm", "-r", b+"/tree/")
	check(0, "rm", b+"/piped.txt")
	s.expect("", map[string]string{
		"seed/one.txt":   "one",
		"single/a.txt":   "alpha",
		"copied/one.txt": "one",
	})
}

// An overlay opened on a big terminal stays inside a smaller one: the frame
// keeps its header and the overlay its border. Each used to keep the size it
// opened at — the text preview then blanked the screen, and the QR code and
// the picture were drawn over everything.
func TestOverlaysFollowAShrinkingTerminal(t *testing.T) {
	s := newStore(t)
	s.put("doc.txt", strings.Repeat("a line of text\n", 200))
	s.put("pic.png", string(pngBytes(t, 400, 200)))
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))

	u := startTUIWith(t, h, append([]string{"S3DUCK_IMAGE_PROTOCOL=none"}, noClipboard...))
	u.openProfile(s.name, "")
	u.waitFor("doc.txt", "pic.png")

	// small is what the overlay shows at 60×18, where its title is cut;
	// title is how it is recognised at full size.
	framed := func(what, small, title string) {
		t.Helper()
		u.resize(60, 18)
		screen := u.waitFor("S3Duck", small)
		lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
		bottom := -1
		for i, l := range lines {
			if strings.ContainsAny(l, "╚└") {
				bottom = i
			}
		}
		if bottom < 0 || bottom >= len(lines)-1 {
			t.Errorf("%s: no bottom border above the last line after shrinking:\n%s", what, screen)
		}
		u.press("Escape")
		u.resize(screenCols, screenRows)
		u.waitGone(title)
	}

	u.highlight("doc.txt")
	u.typeText("P")
	u.waitFor("doc.txt —", "a line of text")
	framed("text preview", "a line of text", "doc.txt —")

	u.highlight("pic.png")
	u.typeText("P")
	u.waitFor("pic.png — png 400×200")
	framed("image preview", "▀", "pic.png — png")

	u.highlight("doc.txt")
	u.press("C-w")
	u.waitFor("Presigned link expiry for")
	u.press("Enter")
	u.waitFor("Clipboard unavailable", "QR code")
	screen := u.screen()
	link := linkAfter(t, screen, "Clipboard unavailable")
	u.press("Right", "Enter")
	u.waitForQR(link)

	// Too small for the whole code, the overlay says so rather than show a
	// cut one (which looks like a code and scans as nothing); grown back, the
	// code returns.
	u.resize(60, 18)
	screen = u.waitFor("S3Duck", "too small for the code")
	if strings.Contains(screen, "▀▀▀▀▀") {
		t.Errorf("part of a QR code is still on screen:\n%s", screen)
	}
	u.resize(screenCols, screenRows)
	u.waitForQR(link)
	u.press("Escape")
	u.waitGone("Esc / Enter / q closes")
}
