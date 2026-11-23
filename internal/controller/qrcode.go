package controller

import (
	"fmt"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/qrterm"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/ui/widgets"
	u "github.com/nexusriot/s3duck-tui/internal/utils"
)

// Button labels of the link result dialog.
const (
	linkBtnOK = "OK"
	linkBtnQR = "QR code"
)

// qrFit reports whether a grid fits the space a page has, with the border
// and the hint line the overlay adds. Before the first draw the size is
// unknown (0×0) and the overlay is tried anyway.
func qrFit(g qrterm.Grid, availW, availH int) bool {
	if availW <= 0 || availH <= 0 {
		return true
	}
	return g.Width+2 <= availW && g.Height+3 <= availH
}

// qrTooBig is the refusal for a code that does not fit content of availW×
// availH, in terminal sizes: the overlay's border and hint plus the frame's
// own chrome, so enlarging the window to the size named is enough.
func qrTooBig(g qrterm.Grid, availW, availH int) string {
	cw, ch := widgets.Chrome()
	return fmt.Sprintf("the code needs a terminal of at least %d×%d and this one is %d×%d; enlarge the window or zoom out (Ctrl+-) and try again",
		g.Width+2+cw, g.Height+3+ch, availW+cw, availH+ch)
}

// showQR overlays link as a QR code. A code that does not fit is refused
// with the size it needs: one cut off at the edge scans as nothing at all.
func (c *Controller) showQR(title, link string) {
	g, err := qrterm.Render(link)
	if err != nil {
		c.error("QR code", err)
		return
	}
	w, h := c.view.ContentSize()
	if !qrFit(g, w, h) {
		c.error("QR code", fmt.Errorf("%s", qrTooBig(g, w, h)))
		return
	}
	var lay *shell.Layer
	tv := newQRView(g)
	tv.SetBorder(true).SetTitle(" " + tview.Escape(title) + " ")
	tv.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyEsc || ev.Key() == tcell.KeyEnter ||
			(ev.Key() == tcell.KeyRune && ev.Rune() == 'q') {
			lay.Close()
			return nil
		}
		return ev
	})
	lay = c.pushModal(tv, g.Width+2, g.Height+3)
	c.view.App.SetFocus(tv)
}

// qrView shows a QR code while it has room for the whole code, and says how
// much room it needs while it has not: the overlay shrinks with the terminal,
// and a code with its edge cut off still looks like one but scans as nothing.
type qrView struct {
	*tview.TextView
	g       qrterm.Grid
	showing bool // the code, rather than the notice, is the text
}

const qrCloseHint = "[gray]Esc / Enter / q closes[-]"

func newQRView(g qrterm.Grid) *qrView {
	tv := tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	tv.SetTextAlign(tview.AlignCenter)
	v := &qrView{TextView: tv, g: g}
	v.setShowing(true)
	return v
}

func (v *qrView) setShowing(code bool) {
	v.showing = code
	if code {
		v.SetWrap(false)
		v.SetText(v.g.Tview() + "\n" + qrCloseHint)
		return
	}
	v.SetWrap(true)
	v.SetText(fmt.Sprintf("[yellow]The window is too small for the code.[-]\nIt needs %d×%d here; enlarge the window and it comes back.\n\n%s",
		v.g.Width, v.g.Height+1, qrCloseHint))
}

// Draw implements tview.Primitive.
func (v *qrView) Draw(screen tcell.Screen) {
	_, _, w, h := v.GetInnerRect()
	if fits := w >= v.g.Width && h >= v.g.Height+1; fits != v.showing {
		v.setShowing(fits)
	}
	v.TextView.Draw(screen)
}

// linkResultText is the body of the dialog shown once a link is made.
func linkResultText(header, link string, copyErr error) string {
	if copyErr != nil {
		return fmt.Sprintf("Clipboard unavailable: %v\n\n%s", copyErr, link)
	}
	return header
}

// showLink copies link to the clipboard and says so, offering the same link
// as a QR code. When the clipboard is unavailable the link is shown to be
// selected by hand — or scanned. Safe from any goroutine.
func (c *Controller) showLink(header, title, link string) {
	copyErr := u.CopyToClipboard(link)
	c.shell.Do(func() {
		var lay *shell.Layer
		modal := tview.NewModal().
			SetText(tview.Escape(linkResultText(header, link, copyErr))).
			AddButtons([]string{linkBtnOK, linkBtnQR}).
			SetDoneFunc(func(_ int, label string) {
				lay.Close()
				if label == linkBtnQR {
					c.showQR(title, link)
				}
			})
		if copyErr != nil {
			modal.SetBackgroundColor(tcell.ColorRed)
		}
		lay = c.pushRaw(modal)
		c.view.App.SetFocus(modal)
	})
}
