// Package theme recolours the whole TUI.
//
// The app is written against the sixteen named terminal colours: tview's own
// styles, widget colours set in code (tcell.ColorBlue for a selection) and
// inline tags in text ("[white]value", "[red]error") all name them. A theme
// is therefore a palette — a mapping from those names to the colours to draw
// instead — applied in one place, a tcell.Screen wrapper that rewrites every
// cell's style on its way to the terminal. Nothing that draws needs to know a
// theme exists, and a widget added later is themed for free.
//
// Colours written as RGB ("[#000000:#ffffff]", as the QR code is) are not
// names, so a theme leaves them alone: that is how something that must keep
// its exact colours opts out.
package theme

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/gdamore/tcell/v2"
)

// FileName is the theme file inside the config directory.
const FileName = "theme.json"

// Default is the built-in look: the terminal's own palette, unchanged.
const Default = "default"

// Path is where the theme file lives.
func Path(homeDir string) string {
	return filepath.Join(homeDir, ".config", "s3duck-tui", FileName)
}

// Names are the colours a theme can remap, as tview's tags and tcell spell
// them. "grey" is accepted as an alias of "gray" when reading a file.
var Names = []string{
	"black", "maroon", "green", "olive", "navy", "purple", "teal", "silver",
	"gray", "red", "lime", "yellow", "blue", "fuchsia", "aqua", "white",
	"darkred",
}

// builtins are the shipped palettes. Only the names a palette changes are
// listed; anything else draws as the terminal has it. The app's own usage
// decides what each name has to work as: black is the background, white the
// text, gray the muted text, blue the selection and dialog background (with
// white text on it), lime the success dialog, red both error text and the
// error dialog, darkred the failed-verify dialog.
var builtins = map[string]map[string]string{
	Default: {},
	// terminal keeps the terminal's own background (a transparent or
	// wallpapered terminal shows through) and changes nothing else.
	"terminal": {
		"black": "default",
	},
	"light": {
		"black":   "#fafafa",
		"white":   "#1f2328",
		"gray":    "#6e7781",
		"silver":  "#57606a",
		"blue":    "#9ec5fe",
		"navy":    "#d0e2ff",
		"green":   "#1a7f37",
		"lime":    "#aceebb",
		"red":     "#cf222e",
		"darkred": "#ffc1c0",
		"yellow":  "#9a6700",
		"olive":   "#7d4e00",
		"aqua":    "#0969da",
		"teal":    "#1b7c83",
		"purple":  "#8250df",
		"fuchsia": "#bf3989",
		"maroon":  "#a40e26",
	},
	"solarized-dark": {
		"black":   "#002b36",
		"white":   "#eee8d5",
		"gray":    "#839496",
		"silver":  "#93a1a1",
		"blue":    "#268bd2",
		"navy":    "#073642",
		"green":   "#859900",
		"lime":    "#5f8700",
		"red":     "#dc322f",
		"darkred": "#a5281b",
		"yellow":  "#b58900",
		"olive":   "#b58900",
		"aqua":    "#2aa198",
		"teal":    "#2aa198",
		"purple":  "#6c71c4",
		"fuchsia": "#d33682",
		"maroon":  "#cb4b16",
	},
	"gruvbox": {
		"black":   "#282828",
		"white":   "#ebdbb2",
		"gray":    "#928374",
		"silver":  "#a89984",
		"blue":    "#458588",
		"navy":    "#076678",
		"green":   "#98971a",
		"lime":    "#79740e",
		"red":     "#fb4934",
		"darkred": "#9d0006",
		"yellow":  "#fabd2f",
		"olive":   "#d79921",
		"aqua":    "#8ec07c",
		"teal":    "#689d6a",
		"purple":  "#d3869b",
		"fuchsia": "#b16286",
		"maroon":  "#cc241d",
	},
}

// Builtins lists the shipped theme names, sorted, for --help and errors.
func Builtins() []string {
	out := make([]string, 0, len(builtins))
	for n := range builtins {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// IsBuiltin reports whether name is a shipped theme.
func IsBuiltin(name string) bool {
	_, ok := builtins[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// Theme is a resolved palette.
type Theme struct {
	Name string
	// remap maps a named colour to what is drawn instead. Targets are always
	// RGB or tcell.ColorDefault, never another name, so applying the map to a
	// style that was already remapped (tview reads cells back and redraws
	// them) changes nothing the second time.
	remap map[tcell.Color]tcell.Color
}

// IsIdentity reports whether the theme changes nothing, in which case the
// screen is used unwrapped.
func (t Theme) IsIdentity() bool { return len(t.remap) == 0 }

// Color returns what c is drawn as under this theme.
func (t Theme) Color(c tcell.Color) tcell.Color {
	if to, ok := t.remap[c]; ok {
		return to
	}
	return c
}

// Style remaps a style's foreground and background.
func (t Theme) Style(st tcell.Style) tcell.Style {
	if len(t.remap) == 0 {
		return st
	}
	fg, bg, _ := st.Decompose()
	return st.Foreground(t.Color(fg)).Background(t.Color(bg))
}

// file is theme.json.
type file struct {
	// Theme is the built-in the colours below adjust. Empty: "default".
	Theme string `json:"theme,omitempty"`
	// Colors maps a colour name to "#rrggbb", another colour name, or
	// "default" (the terminal's own colour).
	Colors map[string]string `json:"colors,omitempty"`
}

// canonicalName normalises a colour name as a key ("Grey" → "gray").
func canonicalName(n string) string {
	n = strings.ToLower(strings.TrimSpace(n))
	if n == "grey" {
		return "gray"
	}
	return n
}

func isRemappable(n string) bool {
	for _, k := range Names {
		if k == n {
			return true
		}
	}
	return false
}

// parseTarget reads a colour value: "default", a name or #rrggbb. Names are
// resolved to their RGB value so a target is never itself remapped.
func parseTarget(v string) (tcell.Color, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "default" || v == "reset" {
		return tcell.ColorDefault, nil
	}
	c := tcell.GetColor(v)
	if c == tcell.ColorDefault {
		return 0, fmt.Errorf("unknown colour %q (use #rrggbb, a colour name or \"default\")", v)
	}
	return c.TrueColor(), nil
}

// build resolves a builtin plus overrides into a Theme, collecting what it
// could not use.
func build(name string, overrides map[string]string) (Theme, []string) {
	var warnings []string
	t := Theme{Name: name, remap: map[tcell.Color]tcell.Color{}}
	apply := func(from, to string, source string) {
		key := canonicalName(from)
		if !isRemappable(key) {
			warnings = append(warnings, fmt.Sprintf("%s: %q is not a colour a theme can change (one of: %s)",
				source, from, strings.Join(Names, ", ")))
			return
		}
		target, err := parseTarget(to)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %s: %v", source, from, err))
			return
		}
		src := tcell.GetColor(key)
		if target == src.TrueColor() {
			delete(t.remap, src) // mapping a name onto its own colour is no change
			return
		}
		t.remap[src] = target
	}
	for from, to := range builtins[name] {
		apply(from, to, "theme "+name)
	}
	// Sorted, so the warnings come out in a stable order.
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		apply(k, overrides[k], FileName)
	}
	return t, warnings
}

// Resolve picks the theme for this run. explicit is --theme or S3DUCK_THEME
// (flag first); it names a built-in and the file is not read at all, so
// "--theme light" always looks like "light". Otherwise the file at path, if
// there is one, names the base and adjusts its colours.
//
// An unknown explicit name is an error: it came from the command line and
// the user is there to read it. Everything wrong with the file is a warning,
// and what could be used of it is used — a typo in a colour must not cost the
// rest of the theme, let alone the app.
func Resolve(explicit, path string) (Theme, []string, error) {
	if explicit = strings.ToLower(strings.TrimSpace(explicit)); explicit != "" {
		if !IsBuiltin(explicit) {
			return Theme{}, nil, fmt.Errorf("unknown theme %q (one of: %s)", explicit, strings.Join(Builtins(), ", "))
		}
		t, w := build(explicit, nil)
		return t, w, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			t, _ := build(Default, nil)
			return t, nil, nil
		}
		t, _ := build(Default, nil)
		return t, []string{fmt.Sprintf("%s: %v (using the default theme)", path, err)}, nil
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		t, _ := build(Default, nil)
		return t, []string{fmt.Sprintf("%s: %v (using the default theme)", path, err)}, nil
	}
	base := strings.ToLower(strings.TrimSpace(f.Theme))
	var warnings []string
	if base == "" {
		base = Default
	} else if !IsBuiltin(base) {
		warnings = append(warnings, fmt.Sprintf("%s: unknown theme %q (one of: %s); its colours apply to the default",
			path, f.Theme, strings.Join(Builtins(), ", ")))
		base = Default
	}
	t, w := build(base, f.Colors)
	if len(f.Colors) > 0 {
		t.Name = base + " + " + FileName
	}
	return t, append(warnings, w...), nil
}

// Screen wraps a tcell.Screen so every cell is drawn through the theme.
// tview draws with SetContent and reads cells back with GetContent; the
// read-back hands out the remapped style, which the next SetContent leaves
// as it is (see Theme.remap).
//
// The theme can be replaced while the app runs (SetTheme): the in-app
// switcher previews each palette as the cursor moves. The pointer is atomic
// because tview draws on its own goroutine's schedule, not necessarily the
// one that switched.
type Screen struct {
	tcell.Screen
	theme atomic.Pointer[Theme]
}

// Wrap returns s drawing through t. An identity theme returns s itself.
func Wrap(s tcell.Screen, t Theme) tcell.Screen {
	if t.IsIdentity() {
		return s
	}
	return NewScreen(s, t)
}

// NewScreen always wraps s, even for an identity theme, so the theme can be
// switched later with SetTheme.
func NewScreen(s tcell.Screen, t Theme) *Screen {
	sc := &Screen{Screen: s}
	sc.SetTheme(t)
	return sc
}

// SetTheme replaces the palette. The next full draw uses it everywhere; a
// caller wanting it at once redraws (tview's Draw clears and repaints).
func (s *Screen) SetTheme(t Theme) {
	s.theme.Store(&t)
}

// Theme is the palette currently drawn through.
func (s *Screen) Theme() Theme {
	if t := s.theme.Load(); t != nil {
		return *t
	}
	return Theme{}
}

func (s *Screen) style(st tcell.Style) tcell.Style {
	if t := s.theme.Load(); t != nil {
		return t.Style(st)
	}
	return st
}

// SetContent implements tcell.Screen.
func (s *Screen) SetContent(x, y int, mainc rune, combc []rune, style tcell.Style) {
	s.Screen.SetContent(x, y, mainc, combc, s.style(style))
}

// Fill implements tcell.Screen.
func (s *Screen) Fill(r rune, style tcell.Style) {
	s.Screen.Fill(r, s.style(style))
}

// SetStyle implements tcell.Screen: the style Clear paints with.
func (s *Screen) SetStyle(style tcell.Style) {
	s.Screen.SetStyle(s.style(style))
}

// Clear implements tcell.Screen. tcell's own Clear fills with the screen's
// style, which is the default style until SetStyle is called — and with a
// theme that changes the background, the default background shows through
// every cell nothing has drawn on yet. Clearing with the themed background
// instead keeps the frame one colour. The identity theme keeps tcell's own
// Clear, so the default look is exactly what it was without a wrapper.
func (s *Screen) Clear() {
	if t := s.theme.Load(); t == nil || t.IsIdentity() {
		s.Screen.Clear()
		return
	}
	s.Screen.Fill(' ', s.style(tcell.StyleDefault.Background(tcell.ColorBlack)))
}

// Named resolves a built-in by name with the colour overrides of the theme
// file at path laid over it — what the in-app switcher shows, and what the
// next start shows once the choice is saved with SaveChoice. A missing or
// unreadable file means no overrides.
func Named(name, path string) (Theme, []string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !IsBuiltin(name) {
		return Theme{}, nil, fmt.Errorf("unknown theme %q (one of: %s)", name, strings.Join(Builtins(), ", "))
	}
	var f file
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &f) // a broken file is reported at startup; here it adds nothing
	}
	t, w := build(name, f.Colors)
	if len(f.Colors) > 0 {
		t.Name = name + " + " + FileName
	}
	return t, w, nil
}

// SaveChoice records name as the base theme in the file at path, keeping its
// colour overrides and any field this build does not know. The write goes to
// a temporary file renamed into place, so a crash cannot leave half a file.
func SaveChoice(name, path string) error {
	name = strings.ToLower(strings.TrimSpace(name))
	if !IsBuiltin(name) {
		return fmt.Errorf("unknown theme %q", name)
	}
	doc := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%s: %v (not overwritten)", path, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	raw, _ := json.Marshal(name)
	doc["theme"] = raw
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".theme-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
