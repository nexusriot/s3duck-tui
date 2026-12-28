package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ops"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

// Object Lock: what keeps a version from being deleted. The version history
// marks the protected versions, leader l (or l there) shows and changes a
// version's retention and legal hold, and a purge says beforehand what it will
// be refused.

// Labels of the lock form, read back by label.
const (
	fieldLockMode   = "Retention"
	fieldLockUntil  = "Until (YYYY-MM-DD)"
	fieldLockHold   = "Legal hold"
	fieldLockBypass = "Bypass governance"

	lockNone = "none"
	holdKeep = "leave as it is"
	holdOn   = "on"
	holdOff  = "off"
)

// parseLockDate reads a retention date: the end of that day, so a version is
// kept through the day named.
func parseLockDate(s string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not a date (want YYYY-MM-DD)", strings.TrimSpace(s))
	}
	return d.Add(24*time.Hour - time.Second), nil
}

// lockChange is what the form asks for.
type lockChange struct {
	// retain says the retention changes, to mode until until; mode "" lifts it.
	retain bool
	mode   string
	until  time.Time
	bypass bool
	// hold is the legal hold to set, nil to leave it.
	hold *bool
}

func (ch lockChange) empty() bool { return !ch.retain && ch.hold == nil }

// planLock works out the change from the form against what the version has.
func planLock(cur model.ObjectLock, mode, until string, hold, bypass bool, now time.Time) (lockChange, error) {
	var ch lockChange
	if hold != cur.LegalHold {
		ch.hold = &hold
	}
	if mode == lockNone {
		mode = ""
	}
	if !cur.Retained(now) {
		cur.Mode, cur.Until = "", time.Time{}
	}
	if mode == "" && cur.Mode == "" {
		return ch, nil
	}
	if mode != "" {
		at, err := parseLockDate(until)
		if err != nil {
			return ch, err
		}
		// The same day as now is no change, whatever its hour.
		if mode == cur.Mode && at.Format(time.DateOnly) == cur.Until.UTC().Format(time.DateOnly) {
			return ch, nil
		}
		ch.until = at
	}
	if err := cur.CheckRetention(mode, ch.until, bypass, now); err != nil {
		return ch, err
	}
	ch.retain, ch.mode = true, mode
	// Only when it is needed: the bypass is a permission of its own, and a
	// caller without it may still extend.
	ch.bypass = bypass && cur.CheckRetention(mode, ch.until, false, now) != nil
	return ch, nil
}

// describe says what the change does, for the confirmation.
func (ch lockChange) describe(what string) string {
	var lines []string
	switch {
	case ch.retain && ch.mode == "":
		lines = append(lines, "The retention is lifted: the version can be deleted.")
	case ch.retain && ch.mode == model.LockCompliance:
		lines = append(lines, fmt.Sprintf("Nobody will be able to delete it, or shorten this, before %s: not you, not an administrator, not the root account. This CANNOT BE UNDONE, and the storage is billed until then.", ch.until.Format(time.DateOnly)))
	case ch.retain:
		lines = append(lines, fmt.Sprintf("It cannot be deleted before %s, except by a caller allowed to bypass governance.", ch.until.Format(time.DateOnly)))
	}
	if ch.bypass {
		lines = append(lines, "This BYPASSES the governance retention in force.")
	}
	if ch.hold != nil {
		if *ch.hold {
			lines = append(lines, "Legal hold on: it cannot be deleted until the hold is released.")
		} else {
			lines = append(lines, "Legal hold released.")
		}
	}
	return "Change the lock of " + what + "?\n\n" + strings.Join(lines, "\n")
}

// confirmLock asks before a change. Compliance retention cannot be undone, so
// it takes typing the date rather than pressing Enter.
func (c *Controller) confirmLock(ch lockChange, what string, onYes func()) {
	if !ch.retain || ch.mode != model.LockCompliance {
		c.confirmThen(ch.describe(what), onYes)
		return
	}
	date := ch.until.Format(time.DateOnly)
	var lay *shell.Layer
	form := tview.NewForm()
	form.SetBorder(true).SetTitle(" COMPLIANCE retention cannot be undone ")
	form.AddTextView("", tview.Escape(ch.describe(what)), 66, 9, true, false)
	form.AddInputField("Type "+date+" to confirm", "", 14, nil, nil)
	form.AddButton("Lock it", func() {
		if strings.TrimSpace(form.GetFormItem(1).(*tview.InputField).GetText()) != date {
			c.error("Not confirmed", fmt.Errorf("type the date, %s, to lock until then", date))
			return
		}
		lay.Close()
		onYes()
	})
	form.AddButton("Cancel", func() { lay.Close() })
	form.SetInputCapture(escapeCloses(&lay))
	form.SetFocus(1)
	lay = c.pushModalClamped(form, 80, 18)
	c.view.App.SetFocus(form)
}

// apply makes the change to one version.
func (ch lockChange) apply(ctx context.Context, mdl *model.Model, bucket *model.Object, key, versionID string) error {
	if ch.retain {
		if err := mdl.PutObjectRetention(ctx, bucket, key, versionID, ch.mode, ch.until, ch.bypass); err != nil {
			return err
		}
	}
	if ch.hold != nil {
		return mdl.PutObjectLegalHold(ctx, bucket, key, versionID, *ch.hold)
	}
	return nil
}

// ObjectLock shows and changes what protects the highlighted object's current
// version, or locks every object of a selection.
func (c *Controller) ObjectLock() {
	if c.remoteOnly("Object Lock") {
		return
	}
	if c.isBulk() {
		c.bulkLock()
		return
	}
	_, obj, ok := c.currentObject()
	if !ok || obj.Ot != model.File {
		return
	}
	c.openLock(c.pane().Bucket(), *obj.FullPath, "", nil)
}

// openLock opens the form for one version ("" is the current one). after, if
// any, runs on the UI goroutine once a change is made.
func (c *Controller) openLock(bucket *model.Object, key, versionID string, after func()) {
	mdl := c.model
	wait, _, ctx, cancel := c.cancellableWait("Reading the lock...")
	go func() {
		defer cancel()
		on, err := mdl.BucketLockEnabled(ctx, bucket)
		var cur model.ObjectLock
		if err == nil && on {
			cur, err = mdl.ObjectLock(ctx, bucket, key, versionID)
		}
		cancelled := ctx.Err() != nil // the deferred cancel runs before the UI does
		c.shell.Do(func() {
			wait.Close()
			switch {
			case cancelled:
			case err != nil:
				c.error("Object Lock", err)
			case !on:
				c.error("Object Lock", fmt.Errorf("%w, so nothing in it can be locked. AWS can turn it on for a versioned bucket; elsewhere it is chosen when the bucket is created", model.ErrNoObjectLock))
			default:
				c.presentLock(mdl, bucket, key, versionID, cur, after)
			}
		})
	}()
}

func (c *Controller) presentLock(mdl *model.Model, bucket *model.Object, key, versionID string, cur model.ObjectLock, after func()) {
	now := time.Now()
	state := cur.Label(now)
	if state == "" {
		state = "not protected"
	}
	what := key
	if versionID != "" {
		what += " (version " + versionID + ")"
	}
	if c.readOnly() {
		c.success(what + ": " + state)
		return
	}
	modes := []string{lockNone, model.LockGovernance, model.LockCompliance}
	note, date, mode := "", "", 0
	if cur.Retained(now) {
		date = cur.Until.UTC().Format(time.DateOnly)
		mode = 1
		if cur.Mode == model.LockCompliance {
			modes, mode = []string{model.LockCompliance}, 0
			note = "\nCOMPLIANCE retention can only be extended."
		}
	}
	var lay *shell.Layer
	form := tview.NewForm()
	form.SetBorder(true).SetTitle(" Object Lock — " + tview.Escape(key) + " ")
	form.AddTextView("Now", tview.Escape(state+note), 56, 2, true, false)
	form.AddDropDown(fieldLockMode, modes, mode, nil)
	form.AddInputField(fieldLockUntil, date, 14, nil, nil)
	form.AddCheckbox(fieldLockHold, cur.LegalHold, nil)
	governed := cur.Retained(now) && cur.Mode == model.LockGovernance
	if governed {
		form.AddCheckbox(fieldLockBypass, false, nil)
	}
	form.AddButton("Save", func() {
		_, m := form.GetFormItemByLabel(fieldLockMode).(*tview.DropDown).GetCurrentOption()
		ch, err := planLock(cur, m,
			form.GetFormItemByLabel(fieldLockUntil).(*tview.InputField).GetText(),
			form.GetFormItemByLabel(fieldLockHold).(*tview.Checkbox).IsChecked(),
			governed && form.GetFormItemByLabel(fieldLockBypass).(*tview.Checkbox).IsChecked(), now)
		if err != nil {
			c.error("Object Lock", err)
			return
		}
		if ch.empty() {
			lay.Close()
			c.success("Nothing changed")
			return
		}
		c.confirmLock(ch, what, func() {
			lay.Close()
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), bucketCallTimeout)
				defer cancel()
				if err := ch.apply(ctx, mdl, bucket, key, versionID); err != nil {
					c.error("Changing the lock failed", err)
					return
				}
				c.logActivity("Object Lock: %s changed (%s)", what, strings.ReplaceAll(ch.describe(what), "\n", " "))
				c.success("Lock changed")
				if after != nil {
					c.shell.Do(after)
				}
			}()
		})
	})
	form.AddButton("Cancel", func() { lay.Close() })
	form.SetInputCapture(escapeCloses(&lay))
	form.SetFocus(1)
	lay = c.pushModalClamped(form, 80, 17)
	c.view.App.SetFocus(form)
}

// bulkLock locks the current version of every object in the selection. What
// each has already differs, so the rules are checked one by one as it runs, and
// an object that may not be changed is reported.
func (c *Controller) bulkLock() {
	if c.readOnlyBlocked("change object locks") {
		return
	}
	c.resolveBulk("Object Lock", func(bucket *model.Object, keys []string) {
		mdl := c.model
		var lay *shell.Layer
		form := tview.NewForm()
		form.SetBorder(true).SetTitle(fmt.Sprintf(" Object Lock — %d objects ", len(keys)))
		form.AddDropDown(fieldLockMode, []string{holdKeep, model.LockGovernance, model.LockCompliance}, 0, nil)
		form.AddInputField(fieldLockUntil, "", 14, nil, nil)
		form.AddDropDown(fieldLockHold, []string{holdKeep, holdOn, holdOff}, 0, nil)
		form.AddCheckbox(fieldLockBypass, false, nil)
		form.AddButton("Apply", func() {
			_, mode := form.GetFormItemByLabel(fieldLockMode).(*tview.DropDown).GetCurrentOption()
			_, hold := form.GetFormItemByLabel(fieldLockHold).(*tview.DropDown).GetCurrentOption()
			bypass := form.GetFormItemByLabel(fieldLockBypass).(*tview.Checkbox).IsChecked()
			var ch lockChange
			if hold != holdKeep {
				on := hold == holdOn
				ch.hold = &on
			}
			if mode != holdKeep {
				at, err := parseLockDate(form.GetFormItemByLabel(fieldLockUntil).(*tview.InputField).GetText())
				if err == nil {
					err = model.ObjectLock{}.CheckRetention(mode, at, false, time.Now())
				}
				if err != nil {
					c.error("Object Lock", err)
					return
				}
				ch.retain, ch.mode, ch.until, ch.bypass = true, mode, at, bypass
			}
			if ch.empty() {
				c.error("Object Lock", fmt.Errorf("nothing to change"))
				return
			}
			c.confirmLock(ch, fmt.Sprintf("%d object(s)", len(keys)), func() {
				lay.Close()
				c.runner().Start(&ops.Batch{
					Verb: "object lock",
					Keys: keys,
					Apply: func(ctx context.Context, key string) error {
						cur, err := mdl.ObjectLock(ctx, bucket, key, "")
						if err != nil {
							return err
						}
						one, err := ch.against(cur, time.Now())
						if err != nil {
							return err
						}
						if one.empty() {
							return ops.ErrUnchanged
						}
						return one.apply(ctx, mdl, bucket, key, "")
					},
				})
			})
		})
		form.AddButton("Cancel", func() { lay.Close() })
		form.SetInputCapture(escapeCloses(&lay))
		lay = c.pushModalClamped(form, 76, 15)
		c.view.App.SetFocus(form)
	})
}

// against narrows a change meant for many versions to one with the lock cur.
func (ch lockChange) against(cur model.ObjectLock, now time.Time) (lockChange, error) {
	if ch.hold != nil && *ch.hold == cur.LegalHold {
		ch.hold = nil
	}
	if ch.retain {
		if cur.Retained(now) && cur.Mode == ch.mode && cur.Until.Equal(ch.until) {
			ch.retain, ch.bypass = false, false
			return ch, nil
		}
		if err := cur.CheckRetention(ch.mode, ch.until, ch.bypass, now); err != nil {
			return ch, err
		}
		ch.bypass = ch.bypass && cur.CheckRetention(ch.mode, ch.until, false, now) != nil
	}
	return ch, nil
}

// lockSampleMax is how many versions a purge looks at beforehand, and the
// version history annotates.
const lockSampleMax = 200

// lockSample picks at most n versions spread over refs.
func lockSample(refs []model.VersionRef, n int) []model.VersionRef {
	var real []model.VersionRef
	for _, r := range refs {
		if !r.IsDeleteMark {
			real = append(real, r)
		}
	}
	if len(real) <= n {
		return real
	}
	out := make([]model.VersionRef, 0, n)
	for i := range n {
		out = append(out, real[i*len(real)/n])
	}
	return out
}

// lockWarning is what a purge should say about protected versions, "" for
// nothing. A lock that cannot be read is no reason to stop.
func lockWarning(ctx context.Context, mdl *model.Model, bucket *model.Object, refs []model.VersionRef) string {
	if on, err := mdl.BucketLockEnabled(ctx, bucket); err != nil || !on {
		return ""
	}
	sample := lockSample(refs, lockSampleMax)
	locks, _ := mdl.ObjectLocks(ctx, bucket, sample)
	return lockWarningText(locks, sample, refs, time.Now())
}

func lockWarningText(locks map[model.VersionRef]model.ObjectLock, sample, refs []model.VersionRef, now time.Time) string {
	n := 0
	for _, l := range locks {
		if l.Protected(now) {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	if all := lockSample(refs, len(refs)); len(sample) < len(all) {
		return fmt.Sprintf("%d of the %d version(s) looked at, out of %d, are under retention or legal hold and will be refused.", n, len(sample), len(all))
	}
	return fmt.Sprintf("%d version(s) are under retention or legal hold and will be refused.", n)
}

// annotateLocks adds each version's lock to the open history.
func (c *Controller) annotateLocks(bucket *model.Object, key string, versions []model.ObjectVersion, list *tview.List, lay *shell.Layer) {
	mdl := c.model
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), bucketCallTimeout)
		defer cancel()
		if on, err := mdl.BucketLockEnabled(ctx, bucket); err != nil || !on {
			return
		}
		var refs []model.VersionRef
		for _, v := range versions[:min(len(versions), lockSampleMax)] {
			refs = append(refs, model.VersionRef{Key: key, VersionID: v.VersionID, IsDeleteMark: v.IsDeleteMark})
		}
		locks, _ := mdl.ObjectLocks(ctx, bucket, refs)
		c.shell.Do(func() {
			if !lay.IsOpen() {
				return
			}
			for i, r := range refs {
				primary, secondary := versionRow(versions[i])
				if label := locks[r].Label(time.Now()); label != "" {
					primary += "  [yellow]" + label + "[-]"
				}
				list.SetItemText(i, primary, secondary)
			}
		})
	}()
}
