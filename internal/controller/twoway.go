package controller

import (
	"path/filepath"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/syncer"
)

// Two-way sync (local ⇄ remote). The planner, the base and the operation are
// internal/syncer's; see the note at the top of its twoway.go for the rules.

// stateDir is where sync state lives: the activity log's directory, so the
// TUI and the headless sync command read and write the same base files.
func (c *Controller) stateDir() string {
	return filepath.Dir(AuditPath(c.params.HomeDir))
}

// previewTwoWay scans both sides, plans, and shows the plan. The base is read
// first: a broken state file stops the run before anything is listed.
func (c *Controller) previewTwoWay(spec syncer.Spec) {
	mdl := c.model
	statePath := syncer.TwoWayStatePath(c.stateDir(), c.profileName(), spec)
	base, err := syncer.LoadBase(statePath)
	if err != nil {
		c.error("Sync", err)
		return
	}
	wait, _, ctx, cancel := c.cancellableWait("Scanning both sides...")
	go func() {
		defer cancel()
		local, remote, err := syncer.Collect(ctx, mdl, spec)
		if err != nil {
			c.shell.Do(wait.Close)
			if ctx.Err() == nil {
				c.error("Sync scan failed", err)
			}
			return
		}
		plan := syncer.PlanTwoWay(local, remote, base, spec.Conflicts, spec.Del)
		text := syncer.TwoWayPlanText(spec.LocalDir, syncer.RemoteLabel(spec.DstBucket, spec.DstPrefix), plan, syncer.PlanRows)
		// Applying a plan with no operations still records the base, which
		// is what a first run between two identical trees is for.
		applicable := len(plan.Ops) > 0 || plan.FirstRun
		c.shell.Do(func() {
			wait.Close()
			c.showPlan(" Two-way sync plan (dry run) ", text, func() {
				c.runTwoWay(spec, plan, base, local, remote, statePath)
			}, applicable)
		})
	}()
}

// runTwoWay applies a reviewed two-way plan through the shared runner; the
// operation records the new base when it is done.
func (c *Controller) runTwoWay(spec syncer.Spec, plan syncer.TwoWayPlan, base syncer.Base, local, remote []model.SyncEntry, statePath string) {
	if c.readOnlyBlocked("sync to remote storage") {
		return
	}
	c.runner().Start(syncer.TwoWayOperation(c.model, spec, plan, base, local, remote, statePath, syncer.RunOptions{
		Workers: c.transferWorkers(),
		Gate:    c.queue,
		Profile: c.profileName(),
		Log:     c.logActivity,
	}))
}
