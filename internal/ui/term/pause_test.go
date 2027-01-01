//go:build unix

package term

import (
	"io"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

// nullTty is a terminal of a fixed size with nobody typing.
type nullTty struct{ stop chan struct{} }

func (n *nullTty) Start() error                { n.stop = make(chan struct{}); return nil }
func (n *nullTty) Drain() error                { close(n.stop); return nil }
func (n *nullTty) Stop() error                 { return nil }
func (n *nullTty) Close() error                { return nil }
func (n *nullTty) NotifyResize(func())         {}
func (n *nullTty) Write(p []byte) (int, error) { return len(p), nil }
func (n *nullTty) Read([]byte) (int, error)    { <-n.stop; return 0, io.EOF }
func (n *nullTty) WindowSize() (tcell.WindowSize, error) {
	return tcell.WindowSize{Width: 80, Height: 24}, nil
}

// Drawing while the terminal is lent out used to hang the app for good.
func TestDrawingWhileSuspended(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	s, err := tcell.NewTerminfoScreenFromTty(&nullTty{})
	if err != nil {
		t.Fatal(err)
	}
	p := &pausable{Screen: s}
	if err := p.Init(); err != nil {
		t.Fatal(err)
	}
	p.Show()
	done := make(chan error, 1)
	go func() {
		if err := p.Suspend(); err != nil {
			done <- err
			return
		}
		p.Show()
		p.Sync()
		err := p.Resume()
		p.Show()
		p.Fini()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("drawing on a suspended screen did not return")
	}
}

// Suspend empties tcell's cells without its lock, so a frame being drawn at
// that moment used to index past the end of them and take the app down.
func TestSuspendWhileDrawing(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	s, err := tcell.NewTerminfoScreenFromTty(&nullTty{})
	if err != nil {
		t.Fatal(err)
	}
	p := &pausable{Screen: s}
	if err := p.Init(); err != nil {
		t.Fatal(err)
	}
	defer p.Fini()

	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			p.Clear()
			p.Fill('.', tcell.StyleDefault)
			p.SetContent(79, 23, 'x', nil, tcell.StyleDefault)
			p.SetCell(79, 23, tcell.StyleDefault, 'x')
			p.Put(79, 23, "x", tcell.StyleDefault)
			p.PutStr(0, 23, "a line of text")
			p.PutStrStyled(0, 23, "a line of text", tcell.StyleDefault)
			p.Get(79, 23)
			p.GetContent(79, 23)
			p.LockRegion(0, 0, 80, 24, false)
			p.Show()
		}
	}()
	for range 200 {
		if err := p.Suspend(); err != nil {
			t.Fatal(err)
		}
		if err := p.Resume(); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	<-stopped

	p.SetContent(1, 1, 'z', nil, tcell.StyleDefault)
	if got, _, _ := p.Get(1, 1); got != "z" {
		t.Errorf("after Resume the screen holds %q, want what was drawn", got)
	}
}
