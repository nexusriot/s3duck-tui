// Package term opens the terminal for the UI and settles which key a control
// byte means before tcell decides.
package term

import (
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// ctrlH is Ctrl+H in xterm's modifyOtherKeys form, which tcell reads as that
// key and nothing else.
const ctrlH = "\x1b[27;5;104~"

// ctrlHTty rewrites the 0x08 byte. A terminal sends 0x08 for Ctrl+H and 0x7f
// for Backspace; tcell reports both as Backspace, which would leave the
// hotkeys panel without its key and make Ctrl+H walk up a folder.
//
// 0x08 never occurs inside a UTF-8 sequence or an escape sequence, so a byte
// can be rewritten without knowing what surrounds it.
type ctrlHTty struct {
	tcell.Tty
	pending []byte
}

func (t *ctrlHTty) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(t.pending) == 0 {
		buf := make([]byte, len(p))
		n, err := t.Tty.Read(buf)
		for _, b := range buf[:n] {
			if b == 0x08 {
				t.pending = append(t.pending, ctrlH...)
			} else {
				t.pending = append(t.pending, b)
			}
		}
		if len(t.pending) == 0 {
			return 0, err
		}
		// An error alongside data comes back on the next Read.
	}
	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}

// TextKey maps Ctrl+H back to Backspace while a text field has the focus:
// some terminals send 0x08 for the Backspace key itself, and there it can
// only mean "delete".
func TextKey(focus tview.Primitive, ev *tcell.EventKey) *tcell.EventKey {
	if ev.Key() != tcell.KeyCtrlH {
		return ev
	}
	switch focus.(type) {
	case *tview.InputField, *tview.TextArea:
		return tcell.NewEventKey(tcell.KeyBackspace, 0, tcell.ModNone)
	}
	return ev
}
