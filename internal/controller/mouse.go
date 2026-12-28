package controller

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/ui/widgets"
)

// enableMouse turns the mouse on: a click selects, a double click opens, the
// wheel scrolls, a click in the other pane goes there and one on a column
// caption sorts by it. Menus and dialogs take clicks as tview does them.
//
// tview's own list opens an item on a single click, and its text views take
// the focus, which would leave the browser's keys with nothing to act on, so
// the browser's widgets answer for themselves. All of them ignore the mouse
// under an overlay: tview hands a click beside a dialog to what is behind it.
func (c *Controller) enableMouse() {
	c.view.App.EnableMouse(true)
	c.view.App.SetMouseCapture((&clicks{}).capture)
	guard := func(f func(tview.MouseAction, *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse)) func(tview.MouseAction, *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		return func(a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
			if c.shell.Depth() > 0 {
				return a, nil
			}
			return f(a, ev)
		}
	}
	for i := range 2 {
		list := c.view.PaneList(i)
		list.SetMouseCapture(guard(func(a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
			return c.listMouse(i, list, a, ev)
		}))
		header := c.view.PaneHeader(i)
		header.SetMouseCapture(guard(func(a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
			x, y := ev.Position()
			if (a == tview.MouseLeftClick || a == tview.MouseLeftDoubleClick) && header.InRect(x, y) && c.browsing {
				left, _, _, _ := header.GetInnerRect()
				if key, ok := sortKeyAt(header.GetText(true), x-left); ok {
					c.sortByColumn(key)
				}
			}
			return a, nil
		}))
		filter := c.view.PaneFilter(i)
		filter.SetMouseCapture(guard(func(a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
			if !c.browsing || i != c.active {
				return a, nil
			}
			return a, ev
		}))
	}
	c.view.Details.SetMouseCapture(guard(func(a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if a == tview.MouseScrollUp || a == tview.MouseScrollDown {
			return a, ev
		}
		return a, nil
	}))
}

func (c *Controller) listMouse(pane int, list *tview.List, a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
	x, y := ev.Position()
	if !list.InRect(x, y) {
		return a, ev
	}
	switch a {
	case tview.MouseScrollUp, tview.MouseScrollDown:
		return a, ev
	case tview.MouseLeftClick, tview.MouseLeftDoubleClick:
	default:
		return a, nil
	}
	if pane != c.active {
		if c.dual {
			c.swapAndFocus()
		}
		return a, nil
	}
	c.view.App.SetFocus(list)
	i := widgets.ListIndexAt(list, y)
	if i < 0 {
		return tview.MouseConsumed, nil
	}
	list.SetCurrentItem(i)
	if a == tview.MouseLeftDoubleClick {
		list.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(p tview.Primitive) { c.view.App.SetFocus(p) })
	}
	return tview.MouseConsumed, nil
}

// sortKeyAt is the column under x in the caption line.
func sortKeyAt(caption string, x int) (sortKey, bool) {
	// A caption is right-aligned in its column (SIZE) or left-aligned, so a
	// column reaches from the end of the caption before it.
	size, date, class := strings.Index(caption, "SIZE"), strings.Index(caption, "MODIFIED"), strings.Index(caption, "CLASS")
	switch {
	case x < 0 || class >= 0 && x >= class:
		return 0, false
	case date >= 0 && x >= date:
		return sortDate, true
	case size >= 0 && x >= size-(colSizeWidth-len("SIZE")):
		return sortSize, true
	}
	return sortName, true
}

// sortByColumn sorts by key, or turns the order round if it already is.
func (c *Controller) sortByColumn(key sortKey) {
	c.mu.Lock()
	if c.sortBy == key {
		c.sortDesc = !c.sortDesc
	} else {
		c.sortBy, c.sortDesc = key, false
	}
	c.mu.Unlock()
	go c.renderList()
}

// clicks tells a double click from two clicks. To tview any two quick ones are
// a double click, wherever they land, and that also uses up the first of the
// next pair.
type clicks struct {
	x, y int
	at   time.Time
}

func (k *clicks) capture(ev *tcell.EventMouse, a tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
	if a != tview.MouseLeftClick && a != tview.MouseLeftDoubleClick {
		return ev, a
	}
	x, y := ev.Position()
	return ev, k.click(x, y, time.Now())
}

func (k *clicks) click(x, y int, now time.Time) tview.MouseAction {
	near := y == k.y && x >= k.x-1 && x <= k.x+1
	if near && now.Sub(k.at) < tview.DoubleClickInterval {
		k.at = time.Time{}
		return tview.MouseLeftDoubleClick
	}
	k.x, k.y, k.at = x, y, now
	return tview.MouseLeftClick
}
