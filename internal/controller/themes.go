package controller

import (
	"strings"

	"github.com/gdamore/tcell/v2"

	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/ui/theme"
)

// applyTheme hands tview a screen that draws through the theme. The default
// theme changes nothing, and then tview builds its own screen exactly as it
// always did.
func (c *Controller) applyTheme() error {
	if c.theme.IsIdentity() {
		return nil
	}
	scr, err := tcell.NewScreen()
	if err != nil {
		return err
	}
	// SetScreen initialises the screen (takes the terminal) itself.
	c.view.App.SetScreen(theme.Wrap(scr, c.theme))
	return nil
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
