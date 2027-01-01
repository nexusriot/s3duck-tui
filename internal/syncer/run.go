package syncer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ops"
)

// RunOptions is what an apply needs from whoever drives it: the TUI's job
// queue and the profile's width, or nothing at all on the command line.
type RunOptions struct {
	// Workers is the pool width; 0 lets the run choose.
	Workers int
	// Gate is the TUI's job queue; nil runs at once.
	Gate ops.Gate
	// Profile names the profile in a two-way state file.
	Profile string
	// Log records what a two-way run left alone; nil drops it.
	Log func(format string, a ...any)
}

// StateDir is where sync keeps its state ($XDG_STATE_HOME/s3duck-tui, by
// default ~/.local/state/s3duck-tui) — the activity log's directory.
func StateDir(homeDir string) string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(homeDir, ".local", "state")
	}
	return filepath.Join(base, "s3duck-tui")
}

// Writes reports whether a run in this direction writes to S3 (and so is
// refused on a read-only profile). A download only writes local files.
func (d Direction) Writes() bool { return d != Download }

// Operation turns a reviewed one-way plan into the runner's operation.
//
// The orchestration — the writes-then-deletes barrier, the worker pool,
// cancellation draining, the failure ledger and the retry plan — is ops.Sync,
// which knows nothing about the sync directions. What is here is turning plan
// entry i into an upload, a download or a server-side copy.
func Operation(mdl *model.Model, spec Spec, plan []Op, o RunOptions) *ops.Sync {
	st := Summarize(plan)
	workers := o.Workers
	if workers <= 0 && spec.Dir == Remote {
		workers = ops.SmallWorkers // the server moves the bytes
	}
	return &ops.Sync{
		Title:      fmt.Sprintf("%s  %s → %s", spec.Dir, spec.SrcLabel(), spec.DstLabel()),
		Units:      Units(plan),
		TotalBytes: st.Bytes,
		// A remote→local sync changes nothing the browser is showing.
		WritesRemote: spec.Dir.Writes(),
		Workers:      workers,
		Gate:         o.Gate,
		Apply: func(ctx context.Context, i int, onProgress func(written int64)) error {
			return ApplyOp(ctx, mdl, spec, plan[i], onProgress)
		},
		Batchable: func(i int) bool {
			return plan[i].Kind == Delete && spec.Dir != Download
		},
		DeleteBatch: func(ctx context.Context, idx []int) map[int]error {
			return deleteRemote(ctx, mdl, spec.DstBucket, spec.DstPrefix, idx, func(i int) string { return plan[i].Rel })
		},
	}
}

// deleteRemote deletes the remote side of plan entries idx in DeleteObjects
// batches, mapping per-key failures back onto entry indexes: a sync that
// removes a thousand extraneous objects costs one request, not a thousand.
func deleteRemote(ctx context.Context, mdl *model.Model, bucket *model.Object, prefix string, idx []int, rel func(int) string) map[int]error {
	keys := make([]string, len(idx))
	byKey := make(map[string]int, len(idx))
	for n, i := range idx {
		keys[n] = prefix + rel(i)
		byKey[keys[n]] = i
	}
	out := map[int]error{}
	for k, err := range mdl.DeleteKeysEach(ctx, bucket, keys) {
		if i, ok := byKey[k]; ok {
			out[i] = err
		}
	}
	return out
}

// TwoWayOperation turns a reviewed two-way plan into the runner's operation,
// which records the new base in statePath once the plan has run. local and
// remote are the scans the plan was made from, base the one it was made
// against.
func TwoWayOperation(mdl *model.Model, spec Spec, plan TwoWayPlan, base Base, local, remote []model.SyncEntry, statePath string, o RunOptions) *ops.Sync {
	upSpec, downSpec := spec, spec
	upSpec.Dir = Upload
	downSpec.Dir = Download
	downSpec.SrcBucket, downSpec.SrcPrefix = spec.DstBucket, spec.DstPrefix

	units := make([]ops.SyncUnit, len(plan.Ops))
	var total int64
	byLabel := map[string]string{}
	for i, op := range plan.Ops {
		units[i] = ops.SyncUnit{Label: op.Label(), Bytes: op.Bytes, Delete: op.Kind == Delete}
		byLabel[op.Label()] = op.Rel
		total += op.Bytes
	}
	scanL, scanR := EntryMap(local), EntryMap(remote)
	rescan := spec
	rescan.Checksum = false // the base compares sizes, times and ETags
	remoteName := RemoteLabel(spec.DstBucket, spec.DstPrefix)

	return &ops.Sync{
		Title:        fmt.Sprintf("two-way  %s ⇄ %s", spec.LocalDir, remoteName),
		Units:        units,
		TotalBytes:   total,
		WritesRemote: true,
		Workers:      o.Workers,
		Gate:         o.Gate,
		Apply: func(ctx context.Context, i int, onProgress func(written int64)) error {
			op := plan.Ops[i]
			if op.Dir == Upload {
				return ApplyOp(ctx, mdl, upSpec, op.Op, onProgress)
			}
			return ApplyOp(ctx, mdl, downSpec, op.Op, onProgress)
		},
		// Only deletes on S3 batch; a local delete is a file removal.
		Batchable: func(i int) bool {
			return plan.Ops[i].Kind == Delete && plan.Ops[i].Dir == Upload
		},
		DeleteBatch: func(ctx context.Context, idx []int) map[int]error {
			return deleteRemote(ctx, mdl, upSpec.DstBucket, upSpec.DstPrefix, idx, func(i int) string { return plan.Ops[i].Rel })
		},
		After: func(ctx context.Context, res ops.Result) error {
			if res.Canceled {
				// What a cancelled run finished is not known unit by unit;
				// the next run re-detects it from the old base instead.
				return nil
			}
			failed := map[string]bool{}
			deletesSkipped := false
			for _, f := range res.Failures {
				if rel, ok := byLabel[f.Label]; ok {
					failed[rel] = true
				} else {
					deletesSkipped = true // the barrier's synthetic entry
				}
			}
			isDelete := map[string]bool{}
			for _, op := range plan.Ops {
				if op.Kind == Delete {
					isDelete[op.Rel] = true
				}
			}
			done := func(rel string) bool {
				return !failed[rel] && !(deletesSkipped && isDelete[rel])
			}
			nowL, nowR, err := Collect(ctx, mdl, rescan)
			if err != nil {
				return fmt.Errorf("listing both sides again to record the result: %w", err)
			}
			next := NextBase(base, plan, scanL, scanR, EntryMap(nowL), EntryMap(nowR), done)
			if o.Log != nil {
				for _, cf := range plan.Conflicts {
					o.Log("two-way sync: conflict left alone: %s (%s)", cf.Rel, cf.Reason)
				}
			}
			return SaveBase(statePath, StateFile{
				Profile: o.Profile, Local: spec.LocalDir, Remote: remoteName,
				Updated: time.Now().UTC(), Entries: next,
			})
		},
	}
}

// TwoWayStatePath is StatePath for a two-way spec.
func TwoWayStatePath(stateDir, profile string, spec Spec) string {
	return StatePath(stateDir, profile, spec.LocalDir, RemoteLabel(spec.DstBucket, spec.DstPrefix))
}
