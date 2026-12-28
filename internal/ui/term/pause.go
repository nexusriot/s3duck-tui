package term

import (
	"sync"

	"github.com/gdamore/tcell/v2"
)

// pausable is a screen that draws nothing between Suspend and Resume, while
// the terminal belongs to an editor or a command. tcell empties its cells in
// Suspend but remembers the size, and a Show then never returns: it steps back
// one column for every cell it cannot find, holding the lock Resume needs. The
// app does draw then, whenever a transfer or a request reports back.
type pausable struct {
	tcell.Screen
	// mu is held while drawing, so Suspend starts after a Show has finished
	// and every later one sees off.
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
