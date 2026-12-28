package controller

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/ui/term"
	"github.com/nexusriot/s3duck-tui/internal/ui/theme"
)

// applyTheme hands tview a screen that draws through the theme. The screen is
// wrapped even for the default theme, whose palette is empty and changes no
// cell, so the in-app switcher (ChooseTheme) can replace the palette later
// without rebuilding the screen.
func (c *Controller) applyTheme() error {
	scr, err := term.NewScreen()
	if err != nil {
		return err
	}
	c.themeScreen = theme.NewScreen(scr, c.theme)
	// SetScreen initialises the screen (takes the terminal) itself.
	c.view.App.SetScreen(c.themeScreen)
	return nil
}

// setTheme switches the palette the screen draws through. The caller is on
// the UI goroutine, whose event handling ends in a full redraw.
func (c *Controller) setTheme(t theme.Theme) {
	c.theme = t
	if c.themeScreen != nil {
		c.themeScreen.SetTheme(t)
	}
}

// themeChoices is what the switcher lists: the built-ins, the current one
// first marked, in their sorted order.
func themeChoices() []string { return theme.Builtins() }

// baseThemeName strips the " + theme.json" suffix a theme with overrides
// carries, leaving the built-in it is based on.
func baseThemeName(name string) string {
	if i := strings.Index(name, " + "); i >= 0 {
		return name[:i]
	}
	return name
}

// ChooseTheme lists the built-in themes and previews each as the cursor
// moves onto it, so the choice is made by looking rather than by name. Enter
// keeps the highlighted theme for this run, s also saves it to theme.json as
// the default for the next start (keeping the file's colour overrides, which
// the preview already shows), and Esc puts back the theme the switcher opened
// with.
func (c *Controller) ChooseTheme() {
	var lay *shell.Layer
	orig := c.theme
	path := theme.Path(c.params.HomeDir)
	names := themeChoices()

	list := tview.NewList().ShowSecondaryText(false)
	list.SetSelectedBackgroundColor(tcell.ColorBlue)
	list.SetSelectedTextColor(tcell.ColorWhite)
	list.SetBorder(true).SetTitle(" Theme — Enter: use · s: save as default · Esc: cancel ")

	current := 0
	for i, n := range names {
		label := n
		if n == baseThemeName(orig.Name) {
			label += "  (current)"
			current = i
		}
		list.AddItem(label, "", 0, nil)
	}

	preview := func(i int) {
		if i < 0 || i >= len(names) {
			return
		}
		if t, _, err := theme.Named(names[i], path); err == nil {
			c.setTheme(t)
		}
	}
	list.SetCurrentItem(current)
	list.SetChangedFunc(func(i int, _ string, _ string, _ rune) { preview(i) })

	keep := func(save bool) {
		i := list.GetCurrentItem()
		lay.Close()
		if i < 0 || i >= len(names) {
			return
		}
		name := names[i]
		c.logActivity("theme: %s", c.theme.Name)
		if !save {
			c.queue.SetNotice(fmt.Sprintf(" theme: %s (this run; s in the switcher saves it) ", name))
			return
		}
		if err := theme.SaveChoice(name, path); err != nil {
			c.error("Theme", err)
			return
		}
		c.queue.SetNotice(fmt.Sprintf(" theme: %s, saved to %s ", name, theme.FileName))
	}
	list.SetSelectedFunc(func(int, string, string, rune) { keep(false) })
	list.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		switch {
		case ev.Key() == tcell.KeyEsc:
			c.setTheme(orig)
			lay.Close()
			return nil
		case ev.Key() == tcell.KeyRune && ev.Rune() == 's':
			keep(true)
			return nil
		}
		return ev
	})
	lay = c.pushModal(list, 60, len(names)+2)
}

// reportThemeWarnings says once, at startup, what theme.json asked for that
// could not be used — the keymap's rule: a colour that silently does nothing
// leaves the user guessing.
func (c *Controller) reportThemeWarnings() {
	if c.theme.Name != theme.Default {
		c.logActivity("theme: %s", c.theme.Name)
	}
	if len(c.themeWarnings) == 0 {
		return
	}
	for _, w := range c.themeWarnings {
		c.logActivity("theme: %s", w)
	}
	msg := c.view.NewErrorMessageQ("Theme", strings.Join(c.themeWarnings, "; "))
	var lay *shell.Layer
	msg.SetDoneFunc(func(int, string) { lay.Close() })
	lay = c.pushModal(msg, 90, 10)
}
