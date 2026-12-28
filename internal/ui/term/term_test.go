package term

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type fakeTty struct {
	tcell.Tty
	r io.Reader
}

func (f fakeTty) Read(p []byte) (int, error) { return f.r.Read(p) }

func TestCtrlHIsToldFromBackspace(t *testing.T) {
	in := "a\x08\x7fé\x08"
	want := "a" + ctrlH + "\x7fé" + ctrlH
	for _, size := range []int{1, 3, 128} { // the reader's buffer may be smaller than the rewrite
		tty := &ctrlHTty{Tty: fakeTty{r: bytes.NewReader([]byte(in))}}
		var got []byte
		buf := make([]byte, size)
		for {
			n, err := tty.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Fatal(err)
				}
				break
			}
		}
		if string(got) != want {
			t.Errorf("buffer %d: %q, want %q", size, got, want)
		}
	}
}

func TestTextKey(t *testing.T) {
	h := tcell.NewEventKey(tcell.KeyCtrlH, 0, tcell.ModCtrl)
	if got := TextKey(tview.NewInputField(), h).Key(); got != tcell.KeyBackspace {
		t.Errorf("in a text field: %v, want Backspace", got)
	}
	if got := TextKey(tview.NewList(), h).Key(); got != tcell.KeyCtrlH {
		t.Errorf("in a list: %v, want Ctrl+H", got)
	}
}
