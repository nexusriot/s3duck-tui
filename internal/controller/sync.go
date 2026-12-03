package controller

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/syncer"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/ui/widgets"
)

// The sync engine — scanning, planning, applying, the two-way base — is
// internal/syncer, shared with the headless sync command. What is here is
// the form, the plan preview and the hand-off to the runner.

// Sync opens the sync dialog for the current bucket + prefix, which is always
// the source (upload aside). The preview is always shown first — sync is the
// one operation here that can both overwrite and (optionally) delete, so it
// never runs unreviewed.
func (c *Controller) Sync() {
	if c.remoteOnly("Sync") {
		return
	}
	if c.pane().Bucket() == nil {
		c.error("Sync", fmt.Errorf("open a bucket first"))
		return
	}

	bucket := c.pane().Bucket()
	prefix := model.NormalizePrefix(c.pane().Path())

	// In dual-pane mode the other pane is the obvious remote destination. Read
	// it here, on the UI goroutine: c.dual/c.active are pane-switch state the
	// goroutine below must not touch (the pane's own contents are locked, but
	// which pane is "other" is not).
	dstName, dstPrefix := *bucket.Key, prefix
	if c.dual {
		if o := c.other(); o.Bucket() != nil {
			dstName = *o.Bucket().Key
			dstPrefix = model.NormalizePrefix(o.Path())
		}
	}

	// The destination-bucket dropdown needs the bucket list, which is a network
	// call; fetch it off the UI goroutine and fall back to just this bucket.
	mdl := c.model
	go func() {
		bucketNames := []string{*bucket.Key}
		if list, err := mdl.ListBuckets(context.Background()); err == nil {
			bucketNames = bucketNames[:0]
			for _, b := range list {
				if b != nil && b.Key != nil {
					bucketNames = append(bucketNames, *b.Key)
				}
			}
			if len(bucketNames) == 0 {
				bucketNames = []string{*bucket.Key}
			}
		}

		c.shell.Do(func() {
			// A profile switch while the bucket list loaded: the form would
			// scan and apply this profile's bucket names through the other
			// profile's client (previewSync and runSync read c.model).
			if c.model != mdl || !c.browsing {
				return
			}
			c.showSyncForm(bucket, prefix, bucketNames, dstName, dstPrefix)
		})
	}()
}

// showSyncForm builds and displays the sync dialog. Runs on the UI goroutine.
func (c *Controller) showSyncForm(bucket *model.Object, prefix string, bucketNames []string, dstName, dstPrefix string) {
	// lay is assigned at the bottom; the buttons below fire only after that.
	var lay *shell.Layer
	localDefault := strings.TrimSuffix(c.resolveDownloadDir(), string(os.PathSeparator))
	form := c.view.NewSyncForm(syncer.RemoteLabel(bucket, prefix), localDefault,
		syncer.DirectionLabels(), bucketNames, dstName, dstPrefix, syncer.ConflictPolicyLabels())

	readSpec := func() (syncer.Spec, error) {
		dirIdx, _ := form.GetFormItemByLabel(widgets.FieldSyncDirection).(*tview.DropDown).GetCurrentOption()
		// "~" is expanded as everywhere else a directory is typed; left alone
		// it named a directory literally called "~" under the working
		// directory, which a download sync then created.
		localDir := expandHome(strings.TrimSpace(form.GetFormItemByLabel(widgets.FieldSyncLocalDir).(*tview.InputField).GetText()), c.params.HomeDir)
		_, dstBucketName := form.GetFormItemByLabel(widgets.FieldSyncDstBucket).(*tview.DropDown).GetCurrentOption()
		dstPfx := model.NormalizeTypedPrefix(form.GetFormItemByLabel(widgets.FieldSyncDstPrefix).(*tview.InputField).GetText())
		del := form.GetFormItemByLabel(widgets.FieldSyncDelete).(*tview.Checkbox).IsChecked()
		sum := form.GetFormItemByLabel(widgets.FieldSyncChecksum).(*tview.Checkbox).IsChecked()
		excl := syncer.ParseExcludes(form.GetFormItemByLabel(widgets.FieldSyncExclude).(*tview.InputField).GetText())
		policy, _ := form.GetFormItemByLabel(widgets.FieldSyncConflicts).(*tview.DropDown).GetCurrentOption()

		spec := syncer.Spec{Dir: syncer.Direction(dirIdx), Del: del, LocalDir: localDir, Checksum: sum, Exclude: excl,
			Trash: c.trashPrefix(), Conflicts: syncer.ConflictPolicy(policy)}
		switch spec.Dir {
		case syncer.Upload, syncer.Both:
			spec.DstBucket, spec.DstPrefix = bucket, prefix
		case syncer.Download:
			spec.SrcBucket, spec.SrcPrefix = bucket, prefix
		case syncer.Remote:
			spec.SrcBucket, spec.SrcPrefix = bucket, prefix
			spec.DstBucket, spec.DstPrefix = model.BucketObject(dstBucketName), dstPfx
		}
		return spec, spec.Validate()
	}

	form.AddButton("Preview", func() {
		spec, err := readSpec()
		lay.Close()
		if err != nil {
			c.error("Sync", err)
			return
		}
		c.previewSpec(spec)
	})
	form.AddButton("Save job…", func() {
		// The form stays open behind the name prompt, so a refused spec
		// can be fixed and a saved one previewed straight away.
		spec, err := readSpec()
		if err != nil {
			c.error("Sync", err)
			return
		}
		c.saveSyncJob(spec)
	})
	form.AddButton("Browse…", func() {
		// The picker is pushed as its own layer over this form; closing it —
		// chosen OR canceled — reveals the form with everything still typed
		// in. (It used to remove and conditionally re-add the form, so
		// canceling the picker discarded the whole form.)
		c.chooseDir(c.params.HomeDir, func(chosen string) {
			form.GetFormItemByLabel(widgets.FieldSyncLocalDir).(*tview.InputField).
				SetText(strings.TrimSuffix(chosen, string(os.PathSeparator)))
		})
	})
	form.AddButton("Cancel", func() { lay.Close() })

	form.SetInputCapture(escapeCloses(&lay))
	lay = c.pushModal(form, 82, syncFormHeight)
}

// syncFormHeight sizes the sync dialog.
const syncFormHeight = 23

// previewSync scans both sides off the UI goroutine and shows the plan with an
// Apply button. Scanning is a paginated listing (or a filesystem walk), so it
// runs behind a "Scanning…" modal.
// previewSpec previews a spec in whichever way its direction needs.
func (c *Controller) previewSpec(spec syncer.Spec) {
	if spec.Dir == syncer.Both {
		c.previewTwoWay(spec)
		return
	}
	c.previewSync(spec)
}

func (c *Controller) previewSync(spec syncer.Spec) {
	mdl := c.model
	wait, _, ctx, cancel := c.cancellableWait("Scanning both sides...")

	go func() {
		defer cancel()
		src, dst, err := syncer.Collect(ctx, mdl, spec)
		if err != nil {
			c.shell.Do(wait.Close)
			if ctx.Err() == nil {
				c.error("Sync scan failed", err)
			}
			return
		}

		ops := syncer.Plan(src, dst, spec.Del)
		text := syncer.PlanText(spec.Dir, spec.SrcLabel(), spec.DstLabel(), ops, syncer.PlanRows)

		c.shell.Do(func() {
			wait.Close()
			c.showPlan(" Sync plan (dry run) ", text, func() { c.runSync(spec, ops) }, len(ops) > 0)
		})
	}()
}

// showPlan displays a plan in a scrollable modal. onApply is offered only when
// applicable is true, which is what makes the same widget serve both the sync
// preview and the read-only pane comparison.
func (c *Controller) showPlan(title, text string, onApply func(), applicable bool) {
	// lay is assigned at the bottom; every handler below runs after that.
	var lay *shell.Layer
	tv := tview.NewTextView().SetText(text).SetScrollable(true)
	tv.SetBorder(true).SetTitle(title)

	buttons := tview.NewForm()
	if applicable && onApply != nil {
		buttons.AddButton("Apply", func() {
			lay.Close()
			onApply()
		})
	}
	buttons.AddButton("Close", func() { lay.Close() })

	flex := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(tv, 0, 1, false).
		AddItem(buttons, 3, 0, true)
	flex.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if event.Key() == tcell.KeyEsc {
			lay.Close()
			return nil
		}
		return event
	})
	lay = c.pushModal(flex, 86, 28)
}

// runSync hands a reviewed plan to the shared runner (syncer.Operation).
func (c *Controller) runSync(spec syncer.Spec, plan []syncer.Op) {
	// A remote→local sync only writes to the filesystem, so a read-only
	// profile may still run it; the other directions write objects.
	if spec.Dir.Writes() && c.readOnlyBlocked("sync to remote storage") {
		return
	}
	// Runs on the UI goroutine: the client is captured before the workers
	// start, so a profile switch can't retarget a queued/backgrounded sync.
	c.runner().Start(syncer.Operation(c.model, spec, plan, syncer.RunOptions{
		Workers: c.transferWorkers(),
		Gate:    c.queue,
	}))
}

// ComparePanes diffs the two dual-pane locations without changing anything.
// It answers "are these two prefixes the same?", which the browser otherwise
// cannot express — and it is the same planner the sync preview uses, so the two
// can never disagree about what counts as a difference.
func (c *Controller) ComparePanes() {
	if !c.dual {
		c.error("Compare", fmt.Errorf("compare needs dual-pane mode (Ctrl+O)"))
		return
	}
	// One read of each side, so the two halves of the comparison cannot come
	// from different moments.
	here, there := c.pane().Loc(), c.other().Loc()
	if here.Bucket == nil || there.Bucket == nil {
		c.error("Compare", fmt.Errorf("open a bucket in both panes first"))
		return
	}

	left := syncer.Spec{Dir: syncer.Remote,
		SrcBucket: here.Bucket, SrcPrefix: model.NormalizePrefix(here.Path),
		DstBucket: there.Bucket, DstPrefix: model.NormalizePrefix(there.Path),
		// Each side through its own pane's client: the panes may be on
		// different profiles, and the same bucket name means a different
		// bucket on each.
		DstModel: c.clientFor(c.other())}

	wait, _, ctx, cancel := c.cancellableWait("Comparing both panes...")

	mdl := c.model
	go func() {
		defer cancel()
		src, dst, err := syncer.Collect(ctx, mdl, left)
		if err != nil {
			c.shell.Do(wait.Close)
			if ctx.Err() == nil {
				c.error("Compare failed", err)
			}
			return
		}
		// del=true so entries present only on the right are reported too; a
		// comparison must be symmetric even though the planner is directional.
		// For the same reason the timestamps are dropped: the planner flags a
		// same-size file only when the SOURCE is newer, so a newer copy on the
		// right compared as identical. The report promises names and sizes.
		ops := syncer.Plan(syncer.WithoutMtimes(src), syncer.WithoutMtimes(dst), true)
		text := syncer.ComparePlanText(left.SrcLabel(), left.DstLabel(), ops, syncer.PlanRows)

		c.shell.Do(func() {
			wait.Close()
			c.showPlan(" Pane comparison ", text, nil, false)
		})
	}()
}
