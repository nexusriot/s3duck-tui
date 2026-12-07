//go:build e2e

package e2e

import "testing"

// Several marked files are moved, renamed or restored in one batch — parallel
// copies, the sources removed together — rather than one file at a time.
// These pin that the batch keeps every file's identity and content, and that
// the undo of a batched run puts each one back.

// Marked files moved to another prefix with Ctrl+T, then undone.
func TestMoveMarkedFilesThenUndo(t *testing.T) {
	s := newStore(t)
	files := map[string]string{"a.txt": "alpha", "b c.txt": "bravo", "d+e.txt": "delta", "f%g.txt": "golf"}
	for k, v := range files {
		s.put("src/"+k, v)
	}
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, "src/"))

	u := startTUI(t, h)
	u.openProfile(s.name, "src/")
	u.waitFor("a.txt", "f%g.txt")
	u.press("C-s")
	u.waitFor("Selected: 4")
	u.press("C-t")
	u.waitFor("Destination prefix")
	u.press("Tab", "C-u")
	u.typeText("dst/")
	u.press("Tab", "Enter") // Move
	u.waitFor("Move complete.")
	u.press("Enter")

	moved := map[string]string{}
	for k, v := range files {
		moved["dst/"+k] = v
	}
	s.expect("", moved)

	u.waitGone("Move complete.")
	u.press("u")
	u.waitFor("Undo Move of 4 item(s)?")
	u.press("Enter")
	u.waitFor("Undo complete.", "OK: 4")
	u.press("Enter")

	back := map[string]string{}
	for k, v := range files {
		back["src/"+k] = v
	}
	s.expect("", back)
}

// A pattern rename of marked files (Ctrl+R with several marked), then undone.
func TestBatchRenameMarkedFilesThenUndo(t *testing.T) {
	s := newStore(t)
	s.put("r/one.txt", "1")
	s.put("r/two.txt", "2")
	s.put("r/three.log", "3")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, "r/"))

	u := startTUI(t, h)
	u.openProfile(s.name, "r/")
	u.waitFor("one.txt", "three.log")
	u.press("C-s")
	u.waitFor("Selected: 3")
	u.press("C-r")
	u.waitFor("Batch rename 3 items")
	u.press("C-u")
	u.typeText("new-{name}{ext}")
	u.press("Tab", "Tab", "Tab", "Enter") // Find, Replace, Rename
	u.waitFor("Rename complete.")
	u.press("Enter")
	s.expect("r/", map[string]string{"r/new-one.txt": "1", "r/new-two.txt": "2", "r/new-three.log": "3"})

	u.waitGone("Rename complete.")
	u.press("u")
	u.waitFor("Undo batch rename of 3 item(s)?")
	u.press("Enter")
	u.waitFor("Undo complete.", "OK: 3")
	u.press("Enter")
	s.expect("r/", map[string]string{"r/one.txt": "1", "r/two.txt": "2", "r/three.log": "3"})
}

// Restoring marked files from the trash (R) puts each back at its original
// key and empties its place in the trash.
func TestRestoreMarkedFilesFromTrash(t *testing.T) {
	s := newStore(t)
	const stamp = ".s3duck-trash/20260101-000000/"
	s.put(stamp+"a.txt", "alpha")
	s.put(stamp+"b c.txt", "bravo")
	s.put(stamp+"d+e.txt", "delta")
	s.put("keep.txt", "keep")
	h := newHome(t)
	p := h.profile(s.name, stamp)
	p.Trash = true
	h.writeProfiles(p)

	u := startTUI(t, h)
	u.openProfile(s.name, stamp)
	u.waitFor("a.txt", "d+e.txt")
	u.press("C-s")
	u.waitFor("Selected: 3")
	u.press("R")
	u.waitFor("Restore complete.", "Done: 3")
	u.press("Enter")

	s.expect("", map[string]string{"a.txt": "alpha", "b c.txt": "bravo", "d+e.txt": "delta", "keep.txt": "keep"})
}
