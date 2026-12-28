//go:build unix

package term

import "github.com/gdamore/tcell/v2"

// NewScreen opens the controlling terminal.
func NewScreen() (tcell.Screen, error) {
	tty, err := tcell.NewDevTty()
	if err != nil {
		return nil, err
	}
	s, err := tcell.NewTerminfoScreenFromTty(&ctrlHTty{Tty: tty})
	if err != nil {
		return nil, err
	}
	return &pausable{Screen: s}, nil
}
