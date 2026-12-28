//go:build !unix

package term

import "github.com/gdamore/tcell/v2"

// NewScreen opens the console. Windows reports keys, not bytes, so Ctrl+H and
// Backspace are already told apart.
func NewScreen() (tcell.Screen, error) {
	s, err := tcell.NewScreen()
	if err != nil {
		return nil, err
	}
	return &pausable{Screen: s}, nil
}
