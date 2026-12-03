package widgets

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

func TestScrollHint(t *testing.T) {
	tests := []struct {
		name                   string
		offset, visible, total int
		want                   string
	}{
		{"whole list visible", 0, 20, 15, "Esc / q closes"},
		{"exactly fits", 0, 15, 15, "Esc / q closes"},
		{"no height yet", 0, 0, 48, "Esc / q closes"},
		{
			"top of a longer list", 0, 40, 48,
			"↑/↓ PgUp/PgDn scroll — lines 1-40 of 48 — Esc / q closes",
		},
		{
			"scrolled", 5, 40, 48,
			"↑/↓ PgUp/PgDn scroll — lines 6-45 of 48 — Esc / q closes",
		},
		// tview lets the offset run past the end (and starts it at -1) and
		// clamps it while drawing, so the hint has to clamp it too.
		{
			"offset past the end", 999, 40, 48,
			"↑/↓ PgUp/PgDn scroll — lines 9-48 of 48 — Esc / q closes",
		},
		{
			"offset before the start", -1, 40, 48,
			"↑/↓ PgUp/PgDn scroll — lines 1-40 of 48 — Esc / q closes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scrollHint(tt.offset, tt.visible, tt.total); got != tt.want {
				t.Errorf("scrollHint(%d, %d, %d) = %q, want %q",
					tt.offset, tt.visible, tt.total, got, tt.want)
			}
		})
	}
}

var styleTag = regexp.MustCompile(`\[::[a-z-]+\]`)

// The panel does not word-wrap, so a line wider than the panel is clipped.
func TestHelpTextFitsPanel(t *testing.T) {
	const inner = helpWidth - 2 // borders

	for name, text := range map[string]string{"browser": helpBrowser, "profiles": helpProfiles} {
		for i, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "\t") {
				t.Errorf("%s help line %d contains a tab: %q", name, i+1, line)
			}
			if w := len([]rune(styleTag.ReplaceAllString(line, ""))); w > inner {
				t.Errorf("%s help line %d is %d cells wide, panel fits %d: %q",
					name, i+1, w, inner, line)
			}
		}
	}
}

// Every binding should be listed once: the browser list used to name Ctrl+K
// twice, once as "Command palette" and once as the palette's contents.
func TestHelpKeysAreUnique(t *testing.T) {
	for name, text := range map[string]string{"browser": helpBrowser, "profiles": helpProfiles} {
		seen := make(map[string]int)
		for i, line := range strings.Split(text, "\n") {
			key, ok := helpKey(line)
			if !ok {
				continue
			}
			if prev, dup := seen[key]; dup {
				t.Errorf("%s help lists %q on lines %d and %d", name, key, prev, i+1)
				continue
			}
			seen[key] = i + 1
		}
		if len(seen) == 0 {
			t.Errorf("%s help: no key entries parsed, the test is not checking anything", name)
		}
	}
}

// helpKey pulls the key column out of an entry line ("    Ctrl+N   Create..."),
// reporting false for headings and blank lines.
func helpKey(line string) (string, bool) {
	if !strings.HasPrefix(line, "    ") {
		return "", false
	}
	fields := strings.SplitN(strings.TrimSpace(line), "  ", 2)
	if len(fields) != 2 {
		return "", false
	}
	return strings.TrimSpace(fields[0]), true
}

// The hotkey list is taller than a 24-row terminal, so the panel has to be
// clamped to the space Pages actually has, not to its requested height.
func TestClampToContent(t *testing.T) {
	v := &View{}

	// Before the first draw nothing is known, so the request stands.
	if w, h := v.clampToContent(76, 51); w != 76 || h != 51 {
		t.Errorf("clampToContent before first draw = (%d, %d), want (76, 51)", w, h)
	}

	v.screenW.Store(120)
	v.screenH.Store(50)
	if w, h := v.ContentSize(); w != 118 || h != 50-frameChromeRows {
		t.Errorf("ContentSize() = (%d, %d), want (118, %d)", w, h, 50-frameChromeRows)
	}
	if w, h := v.clampToContent(76, 51); w != 76 || h != 44 {
		t.Errorf("clampToContent on a 50-row terminal = (%d, %d), want (76, 44)", w, h)
	}

	v.screenW.Store(60)
	v.screenH.Store(24)
	if w, h := v.clampToContent(76, 51); w != 58 || h != 18 {
		t.Errorf("clampToContent on a 24-row terminal = (%d, %d), want (58, 18)", w, h)
	}
}

// End-to-end on a simulated 20-row terminal: the list does not fit, so the tail
// must be reachable by scrolling and the scroll keys must not close the panel.
// Both were broken before — the panel was a fixed 44 rows and closed on any key.
func TestHelpPanelScrolls(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init simulation screen: %v", err)
	}
	defer screen.Fini()
	screen.SetSize(80, 20)

	v := &View{}
	// What the frame leaves for Pages on this screen: 80x20.
	v.screenW.Store(82)
	v.screenH.Store(20 + frameChromeRows)

	// The browser panel is now generated from the live keymap, so the test
	// supplies its own long key list: the property being pinned is that a
	// list taller than the terminal stays fully reachable, whatever it holds.
	lines := make([]string, 0, 60)
	for i := 0; i < 59; i++ {
		lines = append(lines, fmt.Sprintf("  key-%02d         action %d", i, i))
	}
	lines = append(lines, "  LAST-LINE      the tail of the list")

	var closed int
	panel := v.HotkeysModal(false, lines, func() { closed++ })
	panel.SetRect(0, 0, 80, 20)

	draw := func() string {
		panel.Draw(screen)
		screen.Show()
		return renderScreen(t, screen)
	}

	first := draw()
	if !strings.Contains(first, "key-00") {
		t.Fatalf("top of the list not drawn:\n%s", first)
	}
	if strings.Contains(first, "LAST-LINE") {
		t.Fatalf("expected the tail of the list to be off-screen:\n%s", first)
	}
	if !strings.Contains(first, "of ") {
		t.Errorf("footer does not report the list length:\n%s", first)
	}

	// The text view is the focus target inside the panel, which is what the
	// application would hand keys to.
	target := focusDeepest(panel)
	send := func(key tcell.Key, r rune) {
		handler := target.InputHandler()
		if handler == nil {
			t.Fatalf("focused primitive %T takes no input", target)
		}
		handler(tcell.NewEventKey(key, r, tcell.ModNone), func(tview.Primitive) {})
	}

	send(tcell.KeyEnd, 0)
	end := draw()
	if !strings.Contains(end, "LAST-LINE") {
		t.Errorf("End did not reveal the end of the list:\n%s", end)
	}
	if closed != 0 {
		t.Errorf("scrolling closed the panel (%d times)", closed)
	}

	send(tcell.KeyPgUp, 0)
	if up := draw(); strings.Contains(up, "LAST-LINE") {
		t.Errorf("PgUp did not scroll back up from the end:\n%s", up)
	}
	if closed != 0 {
		t.Errorf("scrolling closed the panel (%d times)", closed)
	}

	send(tcell.KeyEsc, 0)
	if closed != 1 {
		t.Errorf("Esc closed the panel %d times, want 1", closed)
	}
	send(tcell.KeyRune, 'q')
	if closed != 2 {
		t.Errorf("q closed the panel %d times, want 2", closed-1)
	}
}

// focusDeepest walks the focus chain the way Application.SetFocus does, ending
// at the primitive that would actually receive keys.
func focusDeepest(p tview.Primitive) tview.Primitive {
	for i := 0; i < 10; i++ {
		var next tview.Primitive
		p.Focus(func(q tview.Primitive) { next = q })
		if next == nil || next == p {
			break
		}
		p = next
	}
	return p
}

func renderScreen(t *testing.T, screen tcell.SimulationScreen) string {
	t.Helper()
	cells, w, h := screen.GetContents()
	var b strings.Builder
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if runes := cells[y*w+x].Runes; len(runes) > 0 {
				b.WriteRune(runes[0])
			} else {
				b.WriteRune(' ')
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// The header's identity is literal text: bracketed markers and profile names
// must not be read as colour tags.
func TestIdentityIsNotParsedAsTags(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init simulation screen: %v", err)
	}
	defer screen.Fini()
	screen.SetSize(120, 6)

	v := NewView()
	v.SetIdentity(" [red]prod @ aws  [ANONYMOUS] ", false)
	v.Frame.SetRect(0, 0, 120, 6)
	v.Frame.Draw(screen)
	screen.Show()

	got := renderScreen(t, screen)
	if !strings.Contains(got, "[red]prod @ aws  [ANONYMOUS]") {
		t.Errorf("identity rendered as:\n%s", got)
	}
}

// Error and success modals show object keys verbatim — a bracketed segment
// is part of the key, not a colour tag. (The clipboard fallbacks show a URI
// for the user to copy by hand, so a swallowed segment names another key.)
func TestMessageModalsShowBracketsLiterally(t *testing.T) {
	for name, m := range map[string]*tview.Modal{
		"error":   (&View{}).NewErrorMessageQ("Clipboard unavailable", "s3://b/logs/[draft]/x.txt"),
		"success": (&View{}).NewSuccessMessageQ("Copied s3://b/logs/[draft]/x.txt"),
	} {
		screen := tcell.NewSimulationScreen("UTF-8")
		if err := screen.Init(); err != nil {
			t.Fatal(err)
		}
		screen.SetSize(100, 12)
		m.SetRect(0, 0, 100, 12)
		m.Draw(screen)
		screen.Show()
		if got := renderScreen(t, screen); !strings.Contains(got, "logs/[draft]/x.txt") {
			t.Errorf("%s modal rendered:\n%s", name, got)
		}
		screen.Fini()
	}
}

// The status field carries notices that name objects; brackets in one are text.
func TestStatusIsNotParsedAsTags(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(120, 6)
	v := NewView()
	v.SetStatus(" ✓ restored: [draft].csv ")
	v.Frame.SetRect(0, 0, 120, 6)
	v.Frame.Draw(screen)
	screen.Show()
	if got := renderScreen(t, screen); !strings.Contains(got, "restored: [draft].csv") {
		t.Errorf("status rendered as:\n%s", got)
	}
}

// A centred modal follows the space it is drawn in: inside it when the
// terminal shrinks below the size asked for, back to that size when it grows.
// It used to keep the size it opened at, and drew past the screen.
func TestCenterModalFollowsItsSpace(t *testing.T) {
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()

	box := tview.NewBox()
	m := centerModal(box, 40, 20)
	for _, c := range []struct{ w, h, wantW, wantH int }{
		{100, 50, 40, 20},
		{30, 10, 30, 10},
		{39, 50, 39, 20},
		{100, 50, 40, 20},
	} {
		screen.SetSize(c.w, c.h)
		m.SetRect(0, 0, c.w, c.h)
		m.Draw(screen)
		x, y, w, h := box.GetRect()
		if w != c.wantW || h != c.wantH {
			t.Errorf("in %d×%d: modal is %d×%d, want %d×%d", c.w, c.h, w, h, c.wantW, c.wantH)
		}
		if x < 0 || y < 0 || x+w > c.w || y+h > c.h {
			t.Errorf("in %d×%d: modal at %d,%d %d×%d runs off the space", c.w, c.h, x, y, w, h)
		}
	}
}

// The details panel's box starts and ends on the same rows as the list's box
// beside it: the pane's header and filter lines are outside the list's border,
// so the details column keeps the same one-row margins instead of spanning
// them (a box one row taller at each end, which read as misaligned).
func TestDetailsBoxLinesUpWithTheList(t *testing.T) {
	const w, h = 100, 20
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatalf("init simulation screen: %v", err)
	}
	defer screen.Fini()
	screen.SetSize(w, h)

	v := NewView()
	v.ShowSinglePane()
	v.Pages.SetRect(0, 0, w, h)
	v.Pages.Draw(screen)
	screen.Show()

	rows := strings.Split(renderScreen(t, screen), "\n")
	_, _, listW, _ := v.cols[0].GetRect()
	var listTop, listBottom, detailsTop, detailsBottom = -1, -1, -1, -1
	for y, row := range rows {
		r := []rune(row)
		if len(r) < w {
			continue
		}
		if c := r[0]; c == '┌' || c == '╔' {
			listTop = y
		}
		if c := r[0]; c == '└' || c == '╚' {
			listBottom = y
		}
		if c := r[listW]; c == '┌' || c == '╔' {
			detailsTop = y
		}
		if c := r[listW]; c == '└' || c == '╚' {
			detailsBottom = y
		}
	}
	if listTop < 0 || detailsTop < 0 || listBottom < 0 || detailsBottom < 0 {
		t.Fatalf("borders not found (list %d-%d, details %d-%d):\n%s",
			listTop, listBottom, detailsTop, detailsBottom, strings.Join(rows, "\n"))
	}
	if listTop != detailsTop || listBottom != detailsBottom {
		t.Errorf("list box spans rows %d-%d, details box %d-%d; want the same rows:\n%s",
			listTop, listBottom, detailsTop, detailsBottom, strings.Join(rows, "\n"))
	}
}

// The profile form opened at 75 columns while its widest row needed 77, so
// every input field ran over the dialog's right border. Drawn at the size
// the controller opens it with, the border has to survive on every row.
func TestProfileFormFitsItsDialog(t *testing.T) {
	w := ProfileFormWidth
	form := NewView().NewCreateProfileForm("Create config entry")
	form.AddButton("Save", nil).AddButton("Cancel", nil)
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	screen.SetSize(w+10, ProfileFormHeight+4)
	form.SetRect(0, 0, w, ProfileFormHeight)
	form.Draw(screen)
	for y := 1; y < ProfileFormHeight-1; y++ {
		r, _, _, _ := screen.GetContent(w-1, y)
		if r != '│' && r != '║' {
			t.Errorf("width %d, row %d: right border is %q, a field ran over it", w, y, r)
		}
		if r, _, _, _ := screen.GetContent(w, y); r != ' ' {
			t.Errorf("width %d, row %d: %q drawn past the dialog", w, y, r)
		}
	}
}

func TestFitHelp(t *testing.T) {
	help := "[::b][↓,↑][::-]Down/Up [::b][Enter[][::-]Use [::b][Del[][::-]Delete " +
		"[::b][Ctrl+H][::-]Hotkeys [::b][Ctrl+Q][::-]Quit"
	tests := []struct {
		width int
		want  string
	}{
		{0, help},   // before the first draw
		{200, help}, // fits
		{52, "[::b][↓,↑][::-]Down/Up [::b][Enter[][::-]Use [::b][Ctrl+H][::-]Hotkeys [::b][Ctrl+Q][::-]Quit"},
		{51, "[::b][↓,↑][::-]Down/Up [::b][Ctrl+H][::-]Hotkeys [::b][Ctrl+Q][::-]Quit"},
		// Narrower than even that: keep the first and the last two, and
		// let the frame clip what it must.
		{10, "[::b][↓,↑][::-]Down/Up [::b][Ctrl+H][::-]Hotkeys [::b][Ctrl+Q][::-]Quit"},
	}
	for _, tt := range tests {
		if got := fitHelp(help, tt.width); got != tt.want {
			t.Errorf("width %d:\n got %q\nwant %q", tt.width, got, tt.want)
		}
		if tt.width >= 41 && tview.TaggedStringWidth(fitHelp(help, tt.width)) > tt.width {
			t.Errorf("width %d: result is wider than the line", tt.width)
		}
	}
}

// The hotkey line is centred, so one wider than the frame lost both ends: on
// a 160-column terminal it began mid-hint (",↑]Down/Up") and ended mid-hint
// ("[Ctrl+Q]Q"). It has to start and end on whole hints, at any width.
func TestFooterKeepsWholeHints(t *testing.T) {
	help := "[::b][↓,↑][::-]Down/Up"
	for i := 0; i < 20; i++ {
		help += fmt.Sprintf(" [::b][Ctrl+%c][::-]Action%d", 'A'+i, i)
	}
	help += " [::b][Ctrl+H][::-]Hotkeys [::b][Ctrl+Q][::-]Quit"
	for _, w := range []int{80, 160, 400} {
		v := NewView()
		v.screenW.Store(int32(w))
		v.SetFrameText(help)
		screen := tcell.NewSimulationScreen("UTF-8")
		if err := screen.Init(); err != nil {
			t.Fatal(err)
		}
		screen.SetSize(w, 30)
		v.Frame.SetRect(0, 0, w, 30)
		v.Frame.Draw(screen)
		var line strings.Builder
		for x := 0; x < w; x++ {
			r, _, _, _ := screen.GetContent(x, 28)
			line.WriteRune(r)
		}
		got := strings.TrimSpace(line.String())
		if !strings.HasPrefix(got, "[↓,↑]Down/Up") || !strings.HasSuffix(got, "[Ctrl+H]Hotkeys [Ctrl+Q]Quit") {
			t.Errorf("width %d: footer %q", w, got)
		}
	}
}
