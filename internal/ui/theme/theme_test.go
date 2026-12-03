package theme

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func writeTheme(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEveryBuiltinResolvesCleanly(t *testing.T) {
	for _, name := range Builtins() {
		th, warns, err := Resolve(name, "")
		if err != nil || len(warns) > 0 {
			t.Errorf("%s: err %v, warnings %v", name, err, warns)
		}
		if th.Name != name {
			t.Errorf("%s: resolved as %q", name, th.Name)
		}
		// Every target is RGB or default, so a second pass changes nothing
		// (tview reads cells back and redraws them).
		for _, n := range Names {
			c := tcell.GetColor(n)
			once := th.Color(c)
			if th.Color(once) != once {
				t.Errorf("%s: %s remaps twice (%v → %v)", name, n, once, th.Color(once))
			}
		}
	}
}

func TestDefaultIsIdentity(t *testing.T) {
	th, _, _ := Resolve("", filepath.Join(t.TempDir(), "missing.json"))
	if !th.IsIdentity() || th.Name != Default {
		t.Errorf("no file: %+v", th)
	}
	if th.Color(tcell.ColorBlue) != tcell.ColorBlue {
		t.Error("default theme changed blue")
	}
}

func TestExplicitWinsAndIgnoresFile(t *testing.T) {
	p := writeTheme(t, `{"theme":"gruvbox","colors":{"blue":"#ff0000"}}`)
	th, _, err := Resolve("Light", p)
	if err != nil {
		t.Fatal(err)
	}
	if th.Name != "light" {
		t.Errorf("name %q", th.Name)
	}
	if got := th.Color(tcell.ColorBlue); got != tcell.GetColor("#9ec5fe") {
		t.Errorf("blue drawn as %v, want light's own", got)
	}
	if _, _, err := Resolve("neon", p); err == nil || !strings.Contains(err.Error(), "gruvbox") {
		t.Errorf("unknown explicit theme: %v", err)
	}
}

func TestFileAdjustsItsBase(t *testing.T) {
	p := writeTheme(t, `{"theme":"gruvbox","colors":{"Blue":"#123456","grey":"white","red":"default"}}`)
	th, warns, err := Resolve("", p)
	if err != nil || len(warns) > 0 {
		t.Fatalf("err %v warnings %v", err, warns)
	}
	if th.Name != "gruvbox + theme.json" {
		t.Errorf("name %q", th.Name)
	}
	if th.Color(tcell.ColorBlue) != tcell.GetColor("#123456") {
		t.Error("blue override not applied")
	}
	// A name as a target is pinned to its RGB value, not left to be remapped.
	if got := th.Color(tcell.ColorGray); got != tcell.ColorWhite.TrueColor() {
		t.Errorf("gray → %v", got)
	}
	if th.Color(tcell.ColorRed) != tcell.ColorDefault {
		t.Error("red → default not applied")
	}
	// Untouched names keep the base's colour.
	if th.Color(tcell.ColorBlack) != tcell.GetColor("#282828") {
		t.Error("gruvbox background lost")
	}
}

func TestFileProblemsAreWarnings(t *testing.T) {
	p := writeTheme(t, `{"theme":"neon","colors":{"blue":"not-a-colour","magenta":"#fff","green":"#00ff00"}}`)
	th, warns, err := Resolve("", p)
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 3 {
		t.Fatalf("want 3 warnings (theme, colour, name), got %v", warns)
	}
	if th.Color(tcell.ColorGreen) != tcell.GetColor("#00ff00") {
		t.Error("the usable override was dropped with the bad ones")
	}

	bad := writeTheme(t, `{"theme":`)
	th, warns, _ = Resolve("", bad)
	if !th.IsIdentity() || len(warns) != 1 {
		t.Errorf("malformed file: %+v %v", th, warns)
	}
}

func TestScreenRemapsCells(t *testing.T) {
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	defer sim.Fini()
	th, _, _ := Resolve("light", "")
	s := Wrap(sim, th)
	s.SetContent(0, 0, 'x', nil, tcell.StyleDefault.Foreground(tcell.ColorWhite).Background(tcell.ColorBlack))
	_, _, st, _ := sim.GetContent(0, 0)
	fg, bg, _ := st.Decompose()
	if fg != tcell.GetColor("#1f2328") || bg != tcell.GetColor("#fafafa") {
		t.Errorf("cell drawn %v on %v", fg, bg)
	}
	// RGB colours are not names and pass through: the QR code relies on it.
	s.SetContent(1, 0, 'q', nil, tcell.StyleDefault.Foreground(tcell.GetColor("#000000")))
	_, _, st, _ = sim.GetContent(1, 0)
	if fg, _, _ := st.Decompose(); fg != tcell.GetColor("#000000") {
		t.Errorf("RGB colour remapped to %v", fg)
	}
	if Wrap(sim, Theme{}) != sim {
		t.Error("identity theme should not wrap")
	}
}

func TestSwitchableScreen(t *testing.T) {
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	defer sim.Fini()
	s := NewScreen(sim, Theme{})
	blue := tcell.StyleDefault.Background(tcell.ColorBlue)
	s.SetContent(0, 0, 'x', nil, blue)
	if _, _, st, _ := sim.GetContent(0, 0); st != blue {
		t.Fatalf("identity theme changed the style: %v", st)
	}
	g, _, _ := Resolve("gruvbox", "")
	s.SetTheme(g)
	s.SetContent(0, 0, 'x', nil, blue)
	_, bg, _ := func() (tcell.Color, tcell.Color, tcell.AttrMask) {
		_, _, st, _ := sim.GetContent(0, 0)
		return st.Decompose()
	}()
	if bg != g.Color(tcell.ColorBlue) || bg == tcell.ColorBlue {
		t.Fatalf("switched theme not applied: %v", bg)
	}
	if s.Theme().Name != "gruvbox" {
		t.Errorf("Theme() = %q", s.Theme().Name)
	}
}

func TestNamedKeepsFileOverrides(t *testing.T) {
	p := writeTheme(t, `{"theme":"light","colors":{"blue":"#ff0000"}}`)
	th, warns, err := Named("gruvbox", p)
	if err != nil || len(warns) > 0 {
		t.Fatalf("err %v warns %v", err, warns)
	}
	if th.Color(tcell.ColorBlue) != tcell.GetColor("#ff0000").TrueColor() {
		t.Errorf("override lost: %v", th.Color(tcell.ColorBlue))
	}
	if th.Name != "gruvbox + "+FileName {
		t.Errorf("name %q", th.Name)
	}
	if _, _, err := Named("nope", p); err == nil {
		t.Error("unknown name accepted")
	}
}

func TestSaveChoicePreservesTheRest(t *testing.T) {
	p := writeTheme(t, `{"theme":"light","colors":{"blue":"#ff0000"},"future":1}`)
	if err := SaveChoice("Gruvbox", p); err != nil {
		t.Fatal(err)
	}
	th, warns, err := Resolve("", p)
	if err != nil || len(warns) > 0 {
		t.Fatalf("err %v warns %v", err, warns)
	}
	if th.Name != "gruvbox + "+FileName || th.Color(tcell.ColorBlue) != tcell.GetColor("#ff0000").TrueColor() {
		t.Errorf("resolved %q blue %v", th.Name, th.Color(tcell.ColorBlue))
	}
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), `"future": 1`) {
		t.Errorf("unknown field dropped: %s", data)
	}
	// A new file is created; a broken one is left alone.
	fresh := filepath.Join(t.TempDir(), "sub", FileName)
	if err := SaveChoice("light", fresh); err != nil {
		t.Fatal(err)
	}
	broken := writeTheme(t, `{nope`)
	if err := SaveChoice("light", broken); err == nil {
		t.Error("broken file overwritten")
	}
	if err := SaveChoice("nope", fresh); err == nil {
		t.Error("unknown theme saved")
	}
}
