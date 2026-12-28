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
