//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// mouse sends clicks presses and releases, all at once, at the middle of text, as a terminal
// reports it.
func (u *tui) mouse(text string, clicks int) {
	u.t.Helper()
	screen := u.waitFor(text)
	for y, line := range strings.Split(screen, "\n") {
		if i := strings.Index(line, text); i >= 0 {
			x := utf8.RuneCountInString(line[:i]) + len(text)/2 + 1
			u.typeText(strings.Repeat(fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", x, y+1, x, y+1), clicks))
			return
		}
	}
}

func TestMouse(t *testing.T) {
	s := newStore(t)
	s.put("p/aaa.txt", "a much longer body")
	s.put("p/bbb.txt", "b")
	s.put("p/dir/inside.txt", "c")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, "p/"))

	u := startTUIWith(t, h, nil, "--mouse", "--profile", "e2e", "s3://"+s.name+"/p/")
	u.waitFor("aaa.txt", "bbb.txt")
	u.mouse("bbb.txt", 1)
	u.waitFor("p/bbb.txt") // the details follow the selection
	u.mouse("SIZE", 1)
	u.waitFor("sort:size↑")
	u.mouse("SIZE", 1)
	u.waitFor("sort:size↓")
	u.mouse("dir", 2)
	u.waitFor("inside.txt")
}
