package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rivo/tview"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/session"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/ui/widgets"
)

// trashStamp formats the per-delete folder inside the trash prefix. Second
// resolution: two deletes in the same second are the same user action.
func trashStamp(t time.Time) string { return t.UTC().Format("20060102-150405") }

// trashKeyFor maps an object key onto its place in the trash. The original
// key is preserved in full under the stamp folder — a leading "/" included —
// so a restore is a move back to the tail after the stamp. (Trimming that
// slash restored "/abs/file" to "abs/file", a different key.)
//
//	.s3duck-trash/20260902-181500/docs/report.pdf
func trashKeyFor(trashPrefix, stamp, key string) string {
	return trashPrefix + stamp + "/" + key
}

// restoreKeyFrom is trashKeyFor inverted: given a key inside the trash, the
// original key it was deleted from. It returns "" for a key that is not in
// the trash, or one whose stamp folder holds no original path.
func restoreKeyFrom(trashPrefix, key string) string {
	rest, ok := cutPrefix(key, trashPrefix)
	if !ok {
		return ""
	}
	i := strings.Index(rest, "/")
	if i < 0 || i == len(rest)-1 {
		return ""
	}
	return rest[i+1:]
}

func cutPrefix(s, prefix string) (string, bool) {
	if prefix == "" || !strings.HasPrefix(s, prefix) {
		return s, false
	}
	return s[len(prefix):], true
}

// isTrashed reports whether a key lives in the profile's trash.
func isTrashed(trashPrefix, key string) bool {
	return trashPrefix != "" && strings.HasPrefix(key, trashPrefix)
}

// trashPrefix returns the active profile's trash prefix, or "" when safe
// delete is off.
func (c *Controller) trashPrefix() string {
	if c.activeConfig == nil {
		return ""
	}
	return c.activeConfig.Trashed()
}

// trashTarget moves one delete target under the trash prefix. It is a
// server-side move (copy + delete of exactly what was copied), so no bytes
// cross the wire and the semantics match the ordinary move path.
//
// Deleting something that is *already* in the trash removes it for real:
// otherwise the trash could never be emptied, and each attempt would nest a
// deeper copy of it inside itself.
func (c *Controller) trashTarget(ctx context.Context, mdl *model.Model, bucket *model.Object, t deleteTarget, trash string) error {
	if isTrashed(trash, t.key) {
		key := t.key
		return mdl.Delete(ctx, &key, bucket)
	}
	dst := trashKeyFor(trash, trashStamp(time.Now()), t.key)
	if t.isFolder {
		// MoveKeys wants both prefixes slash-terminated; trashKeyFor keeps
		// the source's trailing slash, so dst already is.
		_, err := mdl.MoveKeys(ctx, bucket, bucket, t.key, dst, true, nil, nil)
		return err
	}
	_, err := mdl.MoveKeys(ctx, bucket, bucket, t.key, dst, false, nil, nil)
	return err
}

// EmptyTrash removes the profile's trash prefix outright, after a confirmation
// stating what it holds. This is the delete that is never diverted.
func (c *Controller) EmptyTrash() {
	trash := c.trashPrefix()
	if trash == "" {
		c.error("Safe delete is off", fmt.Errorf("this profile deletes objects directly, so there is no trash"))
		return
	}
	if c.pane().Bucket() == nil {
		c.error("No bucket", fmt.Errorf("open a bucket first: the trash lives inside one"))
		return
	}
	if c.readOnlyBlocked("empty the trash") {
		return
	}
	bucket := c.pane().Bucket()
	target := deleteTarget{name: trash, key: trash, isFolder: true}

	wait, _, ctx, cancel := c.cancellableWait("Sizing the trash...")
	mdl := c.model
	go func() {
		defer cancel()
		objs, err := mdl.ListObjects(ctx, trash, bucket)
		if err != nil {
			c.shell.Do(wait.Close)
			if ctx.Err() == nil {
				c.error("Cannot size the trash", err)
			}
			return
		}
		for _, o := range objs {
			target.objects++
			target.bytes += o.Size
		}
		if target.objects == 0 {
			c.shell.Do(wait.Close)
			c.success(fmt.Sprintf("The trash (%s) is already empty", trash))
			return
		}
		c.shell.Do(func() {
			wait.Close()
			var confirmLay *shell.Layer
			confirm := c.view.NewConfirm()
			confirm.SetText(fmt.Sprintf(
				"Permanently delete the trash?\n\n%s\n\nThis removes %d object(s), %s.\nThey are not recoverable.",
				tview.Escape(trash), target.objects, widgets.HumanizeBytes(target.bytes)))
			confirm.SetDoneFunc(func(_ int, label string) {
				confirmLay.Close()
				if label != widgets.ConfirmOK {
					return
				}
				// runDelete diverts to the trash for a trash-enabled profile;
				// trashTarget notices the target is already inside the trash
				// and removes it for real.
				c.runDelete([]deleteTarget{target}, bucket)
			})
			confirmLay = c.pushModal(confirm, 70, 12)
		})
	}()
}

// restoreOp is one item on its way back out of the trash: where it lives now
// and the key it was deleted from.
type restoreOp struct {
	src, dst string
	isFolder bool
	// name is the item's mark in the trash listing, dropped once it is
	// restored: a mark left on a row that is gone made the next R, Delete or
	// download in that folder resolve nothing and silently do nothing.
	name string
	// size is a file's listed size, or model.SizeUnknown.
	size int64
}

// RestoreFromTrash moves the marked items (or the highlighted one) out of the
// trash and back to the keys they were deleted from.
func (c *Controller) RestoreFromTrash() {
	trash := c.trashPrefix()
	if trash == "" {
		c.error("Safe delete is off", fmt.Errorf("this profile has no trash to restore from"))
		return
	}
	if c.pane().Bucket() == nil || c.readOnlyBlocked("restore from the trash") {
		return
	}
	names := c.selectedNames()
	if len(names) == 0 {
		if n := c.getSelectedObjectName(); n != "" && n != ".." {
			names = []string{n}
		}
	}
	var ops []restoreOp
	for _, n := range names {
		o, ok := c.pane().Lookup(n)
		if !ok || o.Ot == model.Bucket || o.FullPath == nil {
			continue
		}
		src := *o.FullPath
		dst := restoreKeyFrom(trash, src)
		if dst == "" {
			continue
		}
		size := model.SizeUnknown
		if o.Ot == model.File && o.Size != nil {
			size = *o.Size
		}
		ops = append(ops, restoreOp{src: src, dst: dst, isFolder: o.Ot == model.Folder, name: n, size: size})
	}
	if len(ops) == 0 {
		c.error("Nothing to restore", fmt.Errorf("select items inside %s — only objects in the trash carry the key they came from", trash))
		return
	}

	bucket := c.pane().Bucket()
	mdl := c.model
	pane, scope := c.pane(), c.pane().ScopeKey()
	// A restore writes back to the key the object was deleted from, and
	// nothing stops that key from holding a newer object by now. It goes
	// through the same destination check as every other remote write rather
	// than overwriting the live object on the way out of the trash.
	c.confirmOverwrites(mdl, bucket, "Restore",
		func() ([]string, error) {
			var keys []string
			for _, op := range ops {
				planned, err := mdl.PlannedCopyKeys(context.Background(), bucket, bucket, op.src, op.dst, op.isFolder)
				if err != nil {
					return nil, err
				}
				keys = append(keys, planned...)
			}
			return keys, nil
		},
		func(skip map[string]bool) {
			c.runTrashRestore(mdl, bucket, ops, skip, pane, scope)
		})
}

// runTrashRestore executes the confirmed restores behind a progress modal.
// Runs on the UI goroutine; skip holds the destination keys the user chose to
// leave alone when the overwrite check found them already occupied. (Not to be
// confused with runRestore, which is the Glacier one.)
//
// pane and scope are where the items were marked, captured up front: the
// marks are dropped there, wherever the user has navigated by then.
func (c *Controller) runTrashRestore(mdl *model.Model, bucket *model.Object, ops []restoreOp, skip map[string]bool, pane *session.Pane, scope string) {
	lay, progress, ctx, cancel := c.cancellableWait("Restoring from trash...")
	go func() {
		defer cancel()
		res := newOpResult("Restore")
		canceled := false

		// Marked files go back together: copied in parallel and removed from
		// the trash in one DeleteObjects batch, rather than a HEAD, a copy and
		// a delete each, one file at a time. Only files whose way back is
		// theirs alone are batched — two trash copies of one key restore in
		// order, below, as they always have.
		batched := map[int]bool{}
		dsts := map[string]int{}
		for _, op := range ops {
			if !op.isFolder {
				dsts[op.dst]++
			}
		}
		var moves []model.FileMove
		var idx []int
		for i, op := range ops {
			if op.isFolder || dsts[op.dst] > 1 {
				continue
			}
			batched[i] = true
			if skip[op.dst] {
				continue
			}
			moves = append(moves, model.FileMove{Src: op.src, Dst: op.dst, Size: op.size})
			idx = append(idx, i)
		}
		if len(batched) < 2 {
			batched = nil
		} else {
			c.shell.Do(func() {
				progress.SetText(fmt.Sprintf("Restoring\n%d files", len(moves)))
			})
			errs := mdl.TransferFiles(ctx, bucket, bucket, moves, true, nil)
			moved := map[int]bool{}
			for _, i := range idx {
				moved[i] = true
			}
			for i, op := range ops {
				if !batched[i] {
					continue
				}
				if !moved[i] {
					res.skip() // the user kept what is at the destination
					continue
				}
				if err, bad := errs[op.src]; bad {
					if ctx.Err() != nil {
						canceled = true
						continue
					}
					res.fail(retryItem{label: op.src}, err)
					continue
				}
				res.ok()
				pane.UnselectIn(scope, op.name)
				c.logActivity("Restored %s -> %s", op.src, op.dst)
			}
		}

		for i, op := range ops {
			if batched[i] {
				continue
			}
			if ctx.Err() != nil {
				canceled = true
				break
			}
			i, op := i, op
			c.shell.Do(func() {
				progress.SetText(fmt.Sprintf("Restoring\n%d/%d\n%s", i+1, len(ops), tview.Escape(op.dst)))
			})
			moved, err := mdl.MoveKeys(ctx, bucket, bucket, op.src, op.dst, op.isFolder, skip, nil)
			if err != nil {
				res.fail(retryItem{label: op.src}, err)
				continue
			}
			// Nothing moved with a skip list in force means the user declined
			// this one: it stays in the trash, and reporting it as restored
			// would be a lie about where the object is.
			if moved == 0 && len(skip) > 0 {
				res.skip()
				continue
			}
			res.ok()
			pane.UnselectIn(scope, op.name)
			c.logActivity("Restored %s -> %s", op.src, op.dst)
		}
		c.reportOpResult(lay, progress, res, canceled, nil)
		c.updateList()
	}()
}

// trashSummaryLine describes the safe-delete setting for the profile details
// pane.
func trashSummaryLine(p *cfg.Config) string {
	if p == nil || !p.Trash {
		return "off (delete removes objects)"
	}
	return "on -> " + p.Trashed()
}
