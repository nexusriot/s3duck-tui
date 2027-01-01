package term

import (
	"sync"

	"github.com/gdamore/tcell/v2"
)

// pausable is a screen that draws nothing between Suspend and Resume, while
// the terminal belongs to an editor or a command. The app does draw then,
// whenever a transfer or a request reports back, and tcell is not ready for it:
//
//   - Suspend empties its cells but remembers the size, and a Show then never
//     returns: it steps back one column for every cell it cannot find, holding
//     the lock Resume needs.
//   - It empties them without taking its lock, so a call that is going over the
//     cells at that moment panics on an index past their end, again holding the
//     lock, and the clean-up after the panic waits for it for good.
//
// So every method that touches the cells goes through draw.
type pausable struct {
	tcell.Screen
	// mu is held by each call that touches the cells, so Suspend starts after
	// the one in progress has finished and every later one sees off.
	mu  sync.Mutex
	off bool
}

func (p *pausable) set(off bool) {
	p.mu.Lock()
	p.off = off
	p.mu.Unlock()
}

func (p *pausable) draw(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.off {
		f()
	}
}

func (p *pausable) Show() { p.draw(p.Screen.Show) }
func (p *pausable) Sync() { p.draw(p.Screen.Sync) }

func (p *pausable) Clear() { p.draw(p.Screen.Clear) }

func (p *pausable) Fill(r rune, style tcell.Style) {
	p.draw(func() { p.Screen.Fill(r, style) })
}

func (p *pausable) Put(x, y int, str string, style tcell.Style) (rest string, width int) {
	p.draw(func() { rest, width = p.Screen.Put(x, y, str, style) })
	return rest, width
}

func (p *pausable) PutStr(x, y int, str string) {
	p.draw(func() { p.Screen.PutStr(x, y, str) })
}

func (p *pausable) PutStrStyled(x, y int, str string, style tcell.Style) {
	p.draw(func() { p.Screen.PutStrStyled(x, y, str, style) })
}

func (p *pausable) SetCell(x, y int, style tcell.Style, ch ...rune) {
	p.draw(func() { p.Screen.SetCell(x, y, style, ch...) })
}

func (p *pausable) SetContent(x, y int, primary rune, combining []rune, style tcell.Style) {
	p.draw(func() { p.Screen.SetContent(x, y, primary, combining, style) })
}

func (p *pausable) LockRegion(x, y, width, height int, lock bool) {
	p.draw(func() { p.Screen.LockRegion(x, y, width, height, lock) })
}

// Get and GetContent see a blank cell while the screen is suspended.
func (p *pausable) Get(x, y int) (str string, style tcell.Style, width int) {
	str, width = " ", 1
	p.draw(func() { str, style, width = p.Screen.Get(x, y) })
	return str, style, width
}

func (p *pausable) GetContent(x, y int) (primary rune, combining []rune, style tcell.Style, width int) {
	primary, width = ' ', 1
	//lint:ignore SA1019 deprecated in favour of Get, but tview still calls it.
	p.draw(func() { primary, combining, style, width = p.Screen.GetContent(x, y) })
	return primary, combining, style, width
}

func (p *pausable) Suspend() error {
	p.set(true)
	err := p.Screen.Suspend()
	if err != nil {
		p.set(false)
	}
	return err
}

func (p *pausable) Resume() error {
	err := p.Screen.Resume()
	if err == nil {
		p.set(false)
	}
	return err
}
