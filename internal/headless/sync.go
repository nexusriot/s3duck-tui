package headless

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dustin/go-humanize"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ops"
	"github.com/nexusriot/s3duck-tui/internal/syncer"
)

// sync is the TUI's sync without the TUI: the same scan, the same planner,
// the same ops.Sync with its writes-then-deletes barrier, and — for a
// two-way run — the same base file, so a pair synced from the browser and
// from cron share one history.
func (r *runner) sync(ctx context.Context) error {
	if r.o.jobs {
		return r.listJobs()
	}
	spec, err := r.syncSpec()
	if err != nil {
		return err
	}
	if spec.Dir.Writes() {
		if err := r.refuseWrite("sync to S3"); err != nil {
			return err
		}
	}
	// The trash is the TUI's; a sync's deletions are real ones, so a
	// safe-delete profile needs to be told, as rm does.
	if spec.Del && spec.Dir != syncer.Download && r.prof.Trashed() != "" && !r.o.permanent {
		return fmt.Errorf("profile %q uses safe delete, and sync's deletions bypass the trash: add --permanent, or drop --delete", r.prof.Name)
	}

	// The client follows the bucket the run starts from, as the TUI's does.
	if spec.SrcBucket != nil {
		r.enter(*spec.SrcBucket.Key)
	} else {
		r.enter(*spec.DstBucket.Key)
	}

	if spec.Dir == syncer.Both {
		return r.syncTwoWay(ctx, spec)
	}
	r.note("scanning %s and %s …", spec.SrcLabel(), spec.DstLabel())
	src, dst, err := syncer.Collect(ctx, r.mdl, spec)
	if err != nil {
		return err
	}
	plan := syncer.Plan(src, dst, spec.Del)
	if r.o.dryRun {
		fmt.Fprintln(r.env.Stdout, r.outLines(syncer.PlanText(spec.Dir, spec.SrcLabel(), spec.DstLabel(), plan, len(plan))))
		return nil
	}
	r.note("%s", syncer.PlanText(spec.Dir, spec.SrcLabel(), spec.DstLabel(), plan, syncer.PlanRows))
	if len(plan) == 0 {
		return nil
	}
	return r.apply(ctx, syncer.Operation(r.mdl, spec, plan, r.runOptions()))
}

// syncTwoWay plans and applies a two-way run against the pair's base.
func (r *runner) syncTwoWay(ctx context.Context, spec syncer.Spec) error {
	statePath := syncer.TwoWayStatePath(syncer.StateDir(r.home), r.prof.Name, spec)
	base, err := syncer.LoadBase(statePath)
	if err != nil {
		return err
	}
	remote := syncer.RemoteLabel(spec.DstBucket, spec.DstPrefix)
	r.note("scanning %s and %s …", spec.LocalDir, remote)
	local, remoteEntries, err := syncer.Collect(ctx, r.mdl, spec)
	if err != nil {
		return err
	}
	plan := syncer.PlanTwoWay(local, remoteEntries, base, spec.Conflicts, spec.Del)
	if r.o.dryRun {
		fmt.Fprintln(r.env.Stdout, r.outLines(syncer.TwoWayPlanText(spec.LocalDir, remote, plan, len(plan.Ops)+len(plan.Conflicts))))
		return nil
	}
	r.note("%s", syncer.TwoWayPlanText(spec.LocalDir, remote, plan, syncer.PlanRows))
	// A plan with nothing to do still records the base on a first run,
	// which is what makes the next run's changes visible.
	if len(plan.Ops) == 0 && !plan.FirstRun {
		return nil
	}
	return r.apply(ctx, syncer.TwoWayOperation(r.mdl, spec, plan, base, local, remoteEntries, statePath, r.runOptions()))
}

func (r *runner) runOptions() syncer.RunOptions {
	return syncer.RunOptions{Workers: r.prof.TransferWorkers, Profile: r.prof.Name}
}

// apply runs an operation and turns its result into the command's outcome.
func (r *runner) apply(ctx context.Context, op *ops.Sync) error {
	res := op.Run(ctx, &cliReporter{r: r})
	for _, f := range res.Failures {
		fmt.Fprintf(r.env.Stderr, "%s %s: %s: %s\n", r.prog, r.cmd, f.Label, explain(f.Err))
	}
	if res.Canceled || ctx.Err() != nil {
		return context.Canceled
	}
	if n := res.Failed(); n > 0 {
		return fmt.Errorf("%d of %d operations failed", n, len(op.Units))
	}
	r.note("done: %d operations, %s", res.Done, humanize.IBytes(uint64(res.Bytes)))
	return nil
}

// syncSpec builds the run from --job or from the two operands.
func (r *runner) syncSpec() (syncer.Spec, error) {
	o := r.o
	if o.job != "" {
		if len(o.args) > 0 || o.del || o.checksum || o.twoWay || len(o.exclude) > 0 || o.conflicts != "" {
			return syncer.Spec{}, usagef("--job takes its settings from the job: give no locations, and only --dry-run or --permanent")
		}
		job, ok := syncer.FindJob(r.prof.SyncJobs, o.job)
		if !ok {
			var names []string
			for _, j := range r.prof.SyncJobs {
				names = append(names, j.Name)
			}
			if len(names) == 0 {
				return syncer.Spec{}, fmt.Errorf("profile %q has no saved sync jobs (save one from the TUI's sync form)", r.prof.Name)
			}
			return syncer.Spec{}, fmt.Errorf("profile %q has no sync job %q (it has: %s)", r.prof.Name, o.job, strings.Join(names, ", "))
		}
		return syncer.JobSpec(job, r.home, r.prof.Trashed())
	}

	if len(o.args) != 2 {
		return syncer.Spec{}, usagef("sync needs a source and a destination (or --job NAME)")
	}
	policy, err := syncer.ParseConflictPolicy(o.conflicts)
	if err != nil {
		return syncer.Spec{}, usageErr{err.Error()}
	}
	if o.conflicts != "" && !o.twoWay {
		return syncer.Spec{}, usagef("--conflicts is for --two-way runs")
	}
	spec := syncer.Spec{Del: o.del, Checksum: o.checksum, Exclude: o.exclude, Trash: r.prof.Trashed(), Conflicts: policy}

	a, b := o.args[0], o.args[1]
	isS3 := func(s string) bool { return strings.HasPrefix(s, "s3://") }
	remote := func(s string) (*model.Object, string, error) {
		u, err := parseURI(s)
		if err != nil {
			return nil, "", err
		}
		return model.BucketObject(u.Bucket), model.NormalizePrefix(u.Key), nil
	}
	local := func(s string) (string, error) {
		abs, err := filepath.Abs(s)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	switch {
	case isS3(a) && isS3(b):
		if o.twoWay {
			return spec, usagef("--two-way needs a local directory on one side")
		}
		spec.Dir = syncer.Remote
		if spec.SrcBucket, spec.SrcPrefix, err = remote(a); err != nil {
			return spec, err
		}
		if spec.DstBucket, spec.DstPrefix, err = remote(b); err != nil {
			return spec, err
		}
	case isS3(b):
		spec.Dir = syncer.Upload
		if o.twoWay {
			spec.Dir = syncer.Both
		}
		if spec.LocalDir, err = local(a); err != nil {
			return spec, err
		}
		if spec.DstBucket, spec.DstPrefix, err = remote(b); err != nil {
			return spec, err
		}
	case isS3(a):
		spec.Dir = syncer.Download
		if spec.LocalDir, err = local(b); err != nil {
			return spec, err
		}
		if o.twoWay {
			// Two-way has no source: the remote side is always the "dst".
			spec.Dir = syncer.Both
			if spec.DstBucket, spec.DstPrefix, err = remote(a); err != nil {
				return spec, err
			}
			break
		}
		if spec.SrcBucket, spec.SrcPrefix, err = remote(a); err != nil {
			return spec, err
		}
	default:
		return spec, usagef("one side must be an s3:// location (for two directories, use rsync)")
	}
	if spec.Dir == syncer.Upload || spec.Dir == syncer.Both {
		if fi, err := os.Stat(spec.LocalDir); err != nil || !fi.IsDir() {
			return spec, fmt.Errorf("%s: not a directory", spec.LocalDir)
		}
	}
	if err := spec.Validate(); err != nil {
		return spec, usageErr{err.Error()}
	}
	return spec, nil
}

// listJobs prints the profile's saved sync jobs: name, direction and what
// it syncs, tab-separated.
func (r *runner) listJobs() error {
	if len(r.o.args) > 0 || r.o.job != "" {
		return usagef("--jobs takes no locations")
	}
	if len(r.prof.SyncJobs) == 0 {
		r.note("profile %q has no saved sync jobs", r.prof.Name)
		return nil
	}
	for _, j := range r.prof.SyncJobs {
		fmt.Fprintf(r.env.Stdout, "%s\t%s\t%s\n", j.Name, j.Direction, syncer.JobLine(j))
	}
	return nil
}

// cliReporter is ops.Reporter on stderr: a progress line at most once a
// second, and the operation's own log lines.
type cliReporter struct {
	r    *runner
	mu   sync.Mutex
	last time.Time
}

func (c *cliReporter) Progress(p ops.Progress) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.Phase == "" && time.Since(c.last) < time.Second {
		return
	}
	c.last = time.Now()
	if p.Phase != "" {
		c.r.note("%s …", p.Phase)
		return
	}
	c.r.note("%d/%d  %s / %s", p.Items, p.TotalItems,
		humanize.IBytes(uint64(p.Bytes)), humanize.IBytes(uint64(p.TotalBytes)))
}

// Ask is never reached by a sync, which asks nothing; an answer that
// changes nothing is the safe one.
func (c *cliReporter) Ask(ops.Question) ops.Answer { return ops.AnswerNo }

func (c *cliReporter) Log(format string, args ...any) { c.r.note(format, args...) }
