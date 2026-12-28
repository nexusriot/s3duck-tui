//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

// The preview pages past its first 64 KiB, jumps to the end and back, searches
// the page and follows an object that grows.
func TestPreviewPager(t *testing.T) {
	s := newStore(t)
	var b strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&b, "entry %05d of the log\n", i)
	}
	doc := b.String()
	s.put("p/app.txt", doc)
	h := newHome(t)
	h.file(".config/s3duck-tui/settings.json", `{"follow_seconds":0.5}`)
	h.writeProfiles(h.profile(s.name, "p/"))

	u := startTUI(t, h)
	u.openProfile(s.name, "p/")
	u.waitFor("app.txt")
	u.highlight("p/app.txt")
	u.typeText("P")
	u.waitFor("entry 00000", "truncated")

	u.press("End")
	u.waitFor("entry 19999", "of 449 KiB")
	u.typeText("g")
	u.waitFor("entry 00000")
	u.typeText("/")
	u.typeText("01234")
	u.press("Enter")
	u.waitFor("entry 01234", "match 1 of 1")

	// Down past the end of the first page.
	first := 65536 / len("entry 00000 of the log\n")
	u.typeText("/")
	u.typeText(fmt.Sprintf("%05d", first-1))
	u.press("Enter")
	u.waitFor(fmt.Sprintf("entry %05d", first-1))
	u.press("PageDown")
	u.waitFor(fmt.Sprintf("entry %05d", first+3), "bytes 65,")

	u.typeText("F")
	u.waitFor("following", "entry 19999")
	s.put("p/app.txt", doc+"a new line\n")
	u.waitFor("a new line")
	s.put("p/app.txt", "another file\n")
	u.waitFor("another file", "was replaced")
	u.press("Escape")
	u.waitGone("following")
	u.waitFor("another file")
	u.press("Escape")
	u.waitGone("another file")
}
