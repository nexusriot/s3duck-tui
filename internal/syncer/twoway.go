package syncer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dustin/go-humanize"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// Two-way sync: a local directory and a bucket prefix, each allowed to
// change, reconciled.
//
// A one-way sync needs no memory — the source is right. A two-way one does:
// "a.txt is on the left only" means "created on the left" or "deleted on the
// right", and only the state both sides were in after the last run can say
// which. That state is the base: per path, the size and time the local file
// had and the size, time and ETag the object had when the two were last known
// to agree. A side has changed when it no longer matches its half of the base.
//
//	          local          remote          → action
//	base?  changed?       changed?
//	no     present        absent              upload (new)
//	no     absent         present             download (new)
//	no     present        present             same size: in sync; otherwise conflict
//	yes    changed        unchanged           upload
//	yes    unchanged      changed             download
//	yes    deleted        unchanged           delete remote (or restore, see below)
//	yes    unchanged      deleted             delete local  (or restore)
//	yes    changed        changed/deleted     conflict
//
// Deletions are propagated only with the form's delete box ticked; without
// it the surviving copy is restored to the side it was deleted from, which is
// the safe reading of an ambiguous wish. Conflicts are settled by the chosen
// policy — or, by default, left alone and listed.
//
// The base is written only from what is verified after the run: both sides
// are listed again, and a path is recorded only when it now matches on both
// sides and its source did not move while the run was going. Anything else
// keeps its old base, so the next run sees it as changed again rather than
// silently as agreed.

// ConflictPolicy settles a path that changed on both sides.
type ConflictPolicy int

// Ordered as ConflictPolicyLabels.
const (
	ConflictSkip ConflictPolicy = iota
	ConflictNewer
	ConflictLocal
	ConflictRemote
)

func ConflictPolicyLabels() []string {
	return []string{"leave and list them", "newer wins", "local wins", "remote wins"}
}

// BaseEntry is what both sides held at the last agreement.
type BaseEntry struct {
	LSize int64     `json:"lsize"`
	LMod  time.Time `json:"lmod"`
	RSize int64     `json:"rsize"`
	RMod  time.Time `json:"rmod"`
	RETag string    `json:"retag,omitempty"`
}

// Base is the base of one local directory + bucket prefix pair.
type Base map[string]BaseEntry

// StateFile is the base on disk.
type StateFile struct {
	Profile string    `json:"profile"`
	Local   string    `json:"local"`
	Remote  string    `json:"remote"`
	Updated time.Time `json:"updated"`
	Entries Base      `json:"entries"`
}

// TwoWayOp is one planned action: a one-way operation in one direction.
type TwoWayOp struct {
	Op
	// Dir is Upload (the remote side is written) or Download (the
	// local side is written); Kind says create, update or delete there.
	Dir Direction
}

// label names the operation in plans, progress and failure reports.
func (o TwoWayOp) Label() string {
	switch {
	case o.Dir == Upload && o.Kind == Delete:
		return "delete remote " + o.Rel
	case o.Dir == Download && o.Kind == Delete:
		return "delete local " + o.Rel
	case o.Dir == Upload:
		return "upload " + o.Rel
	default:
		return "download " + o.Rel
	}
}

// Conflict is a path both sides changed, as the plan lists it.
type Conflict struct {
	Rel    string
	Reason string
}

// TwoWayPlan is the reviewed plan.
type TwoWayPlan struct {
	Ops       []TwoWayOp
	Conflicts []Conflict // left alone (policy "leave")
	Settled   int        // conflicts the policy settled into Ops
	FirstRun  bool
}

func EntryMap(es []model.SyncEntry) map[string]model.SyncEntry {
	m := make(map[string]model.SyncEntry, len(es))
	for _, e := range es {
		m[e.Rel] = e
	}
	return m
}

func modClose(a, b time.Time) bool {
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d <= ModTolerance
}

// localChanged reports whether a local file no longer matches the base.
func localChanged(l model.SyncEntry, b BaseEntry) bool {
	return l.Size != b.LSize || !modClose(l.Mod, b.LMod)
}

// remoteChanged reports whether an object no longer matches the base: by
// ETag when both have one (an overwrite changes it whatever the size and
// time say), otherwise by size and time.
func remoteChanged(r model.SyncEntry, b BaseEntry) bool {
	if r.ETag != "" && b.RETag != "" {
		return r.ETag != b.RETag
	}
	return r.Size != b.RSize || !modClose(r.Mod, b.RMod)
}

// sameContent compares a local and a remote entry as well as the entries
// allow: by checksum when both carry one of the same algorithm (known
// true/false), otherwise by size alone (a guess, reported as such).
func sameContent(l, r model.SyncEntry) (same, known bool) {
	if la, _ := model.SumAlgo(l.Sum); la != "" {
		if ra, _ := model.SumAlgo(r.Sum); ra == la {
			return l.Sum == r.Sum, true
		}
	}
	return l.Size == r.Size, false
}

// PlanTwoWay decides what a two-way run does. local and remote are the two
// scans, base the last agreement (nil on a first run).
func PlanTwoWay(local, remote []model.SyncEntry, base Base, policy ConflictPolicy, propagateDeletes bool) TwoWayPlan {
	L, R := EntryMap(local), EntryMap(remote)
	rels := map[string]bool{}
	for r := range L {
		rels[r] = true
	}
	for r := range R {
		rels[r] = true
	}
	for r := range base {
		rels[r] = true
	}
	sorted := make([]string, 0, len(rels))
	for r := range rels {
		sorted = append(sorted, r)
	}
	sort.Strings(sorted)

	plan := TwoWayPlan{FirstRun: len(base) == 0}
	up := func(rel string, kind OpKind, bytes int64, why string) {
		plan.Ops = append(plan.Ops, TwoWayOp{Op{Kind: kind, Rel: rel, Bytes: bytes, Reason: why}, Upload})
	}
	down := func(rel string, kind OpKind, bytes int64, why string) {
		// The remote entry's ETag rides along so the download pins to the
		// listed version without a HEAD.
		plan.Ops = append(plan.Ops, TwoWayOp{Op{Kind: kind, Rel: rel, Bytes: bytes, Reason: why, ETag: R[rel].ETag}, Download})
	}
	// conflict settles or records a path both sides changed. l and r are
	// the sides' entries; a missing side is a deletion.
	conflict := func(rel string, l, r *model.SyncEntry, why string) {
		pick := ""
		switch policy {
		case ConflictLocal:
			pick = "local"
		case ConflictRemote:
			pick = "remote"
		case ConflictNewer:
			switch {
			case l == nil:
				pick = "remote" // changed beats deleted
			case r == nil:
				pick = "local"
			case l.Mod.After(r.Mod.Add(ModTolerance)):
				pick = "local"
			case r.Mod.After(l.Mod.Add(ModTolerance)):
				pick = "remote"
			}
		}
		switch {
		case pick == "local" && l != nil:
			kind := Update
			if r == nil {
				kind = Create
			}
			up(rel, kind, l.Size, why+"; local wins")
		case pick == "local" && propagateDeletes:
			up(rel, Delete, 0, why+"; local wins (deleted)")
		case pick == "remote" && r != nil:
			kind := Update
			if l == nil {
				kind = Create
			}
			down(rel, kind, r.Size, why+"; remote wins")
		case pick == "remote" && propagateDeletes:
			down(rel, Delete, 0, why+"; remote wins (deleted)")
		default:
			if pick != "" {
				why += "; the winning side deleted it and deletions are off"
			} else if policy == ConflictNewer {
				why += "; same modification time"
			}
			plan.Conflicts = append(plan.Conflicts, Conflict{Rel: rel, Reason: why})
			return
		}
		plan.Settled++
	}

	for _, rel := range sorted {
		l, lok := L[rel]
		r, rok := R[rel]
		b, bok := base[rel]
		lp, rp := &l, &r
		if !lok {
			lp = nil
		}
		if !rok {
			rp = nil
		}

		if !bok {
			switch {
			case lok && rok:
				same, known := sameContent(l, r)
				switch {
				case same:
					// In sync (by checksum, or assumed from equal sizes).
				case known:
					conflict(rel, lp, rp, "differs on both sides, no history")
				default:
					conflict(rel, lp, rp, fmt.Sprintf("sizes differ (%s local, %s remote), no history",
						humanize.IBytes(uint64(l.Size)), humanize.IBytes(uint64(r.Size))))
				}
			case lok:
				up(rel, Create, l.Size, "new locally")
			case rok:
				down(rel, Create, r.Size, "new remotely")
			}
			continue
		}

		lch := !lok || localChanged(l, b)
		rch := !rok || remoteChanged(r, b)
		switch {
		case !lok && !rok:
			// Deleted on both sides: nothing left to do.
		case !lch && !rch:
			// Unchanged since the last run.
		case lch && !rch:
			if lok {
				up(rel, Update, l.Size, "changed locally")
			} else if propagateDeletes {
				up(rel, Delete, 0, "deleted locally")
			} else {
				down(rel, Create, r.Size, "deleted locally; restored (deletions are off)")
			}
		case !lch && rch:
			if rok {
				down(rel, Update, r.Size, "changed remotely")
			} else if propagateDeletes {
				down(rel, Delete, 0, "deleted remotely")
			} else {
				up(rel, Create, l.Size, "deleted remotely; restored (deletions are off)")
			}
		default: // both changed
			if lok && rok {
				if same, known := sameContent(l, r); same && known {
					continue // the same edit on both sides
				}
				conflict(rel, lp, rp, "changed on both sides")
			} else if lok {
				conflict(rel, lp, nil, "changed locally, deleted remotely")
			} else {
				conflict(rel, nil, rp, "deleted locally, changed remotely")
			}
		}
	}
	return plan
}

// TwoWayPlanText renders the dry-run plan.
func TwoWayPlanText(localLabel, RemoteLabel string, p TwoWayPlan, maxRows int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sync local ⇄ remote (two-way)\n  local:  %s\n  remote: %s\n\n", localLabel, RemoteLabel)
	if p.FirstRun {
		b.WriteString("First two-way run between these two: there is no history yet, so a path on\n" +
			"both sides is taken as in sync when the sizes match (tick checksum comparison\n" +
			"to be sure) and as a conflict when they do not. Nothing is deleted.\n\n")
	}
	if len(p.Ops) == 0 && len(p.Conflicts) == 0 {
		b.WriteString("Already in sync — nothing to do.")
		return b.String()
	}
	var ups, downs, delR, delL int
	var bytes int64
	for _, op := range p.Ops {
		switch {
		case op.Kind == Delete && op.Dir == Upload:
			delR++
		case op.Kind == Delete:
			delL++
		case op.Dir == Upload:
			ups++
		default:
			downs++
		}
		bytes += op.Bytes
	}
	fmt.Fprintf(&b, "%d upload, %d download, %d delete remote, %d delete local  (%s to transfer)\n",
		ups, downs, delR, delL, humanize.IBytes(uint64(bytes)))
	if p.Settled > 0 {
		fmt.Fprintf(&b, "%d conflict(s) settled by the chosen policy\n", p.Settled)
	}
	if len(p.Conflicts) > 0 {
		fmt.Fprintf(&b, "%d conflict(s) left alone — listed last, untouched by Apply\n", len(p.Conflicts))
	}
	b.WriteString("\n")
	rows := 0
	for _, op := range p.Ops {
		if rows == maxRows {
			fmt.Fprintf(&b, "  ...and %d more\n", len(p.Ops)-rows)
			break
		}
		fmt.Fprintf(&b, "  %-22s  (%s)\n", op.Label(), op.Reason)
		rows++
	}
	if len(p.Conflicts) > 0 {
		b.WriteString("\nConflicts:\n")
		for i, c := range p.Conflicts {
			if i == maxRows {
				fmt.Fprintf(&b, "  ...and %d more\n", len(p.Conflicts)-i)
				break
			}
			fmt.Fprintf(&b, "  ! %s  (%s)\n", c.Rel, c.Reason)
		}
	}
	return b.String()
}

// NextBase computes the base to record after a run. scanL/scanR are the
// sides as planned, nowL/nowR as listed again afterwards, done reports
// whether a planned path's operation is known to have succeeded.
func NextBase(old Base, p TwoWayPlan, scanL, scanR, nowL, nowR map[string]model.SyncEntry, done func(rel string) bool) Base {
	planned := map[string]TwoWayOp{}
	for _, op := range p.Ops {
		planned[op.Rel] = op
	}
	conflicted := map[string]bool{}
	for _, c := range p.Conflicts {
		conflicted[c.Rel] = true
	}
	sameL := func(a, b model.SyncEntry) bool { return a.Size == b.Size && modClose(a.Mod, b.Mod) }
	sameR := func(a, b model.SyncEntry) bool {
		if a.ETag != "" && b.ETag != "" {
			return a.ETag == b.ETag
		}
		return a.Size == b.Size && modClose(a.Mod, b.Mod)
	}

	out := Base{}
	keep := func(rel string) {
		if b, ok := old[rel]; ok {
			out[rel] = b
		}
	}
	rels := map[string]bool{}
	for _, m := range []map[string]model.SyncEntry{scanL, scanR, nowL, nowR} {
		for r := range m {
			rels[r] = true
		}
	}
	for r := range old {
		rels[r] = true
	}
	for rel := range rels {
		op, hasOp := planned[rel]
		if conflicted[rel] || (hasOp && !done(rel)) {
			keep(rel)
			continue
		}
		l, lok := nowL[rel]
		r, rok := nowR[rel]
		if !lok || !rok {
			if !lok && !rok {
				continue // gone from both: forgotten
			}
			// One side only after a run that should have left both or
			// neither: something moved underneath it. Keep what was known.
			keep(rel)
			continue
		}
		sl, slok := scanL[rel]
		sr, srok := scanR[rel]
		ok := l.Size == r.Size
		switch {
		case hasOp && op.Dir == Upload:
			ok = ok && slok && sameL(l, sl) // the uploaded file did not change meanwhile
		case hasOp && op.Dir == Download:
			ok = ok && srok && sameR(r, sr)
		default:
			ok = slok && srok && sameL(l, sl) && sameR(r, sr) // the agreement the plan saw still holds
		}
		if !ok {
			keep(rel)
			continue
		}
		out[rel] = BaseEntry{LSize: l.Size, LMod: l.Mod, RSize: r.Size, RMod: r.Mod, RETag: r.ETag}
	}
	return out
}

// StatePath is where the base of one pair lives: under the state
// directory, named by a hash of the profile, the absolute local directory
// and the remote location, so each pair has its own and none collide.
func StatePath(stateDir, profile, localDir, remote string) string {
	abs, err := filepath.Abs(localDir)
	if err != nil {
		abs = localDir
	}
	h := sha256.Sum256([]byte(profile + "\x00" + abs + "\x00" + remote))
	return filepath.Join(stateDir, "sync", hex.EncodeToString(h[:12])+".json")
}

// LoadBase reads a pair's base. A missing file is a first run; an
// unreadable one is an error — treating it as a first run would turn every
// deletion since the last run into a restore, and every edit into a conflict.
func LoadBase(path string) (Base, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var f StateFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %v (delete it to start the history over)", path, err)
	}
	return f.Entries, nil
}

// SaveBase writes a pair's base through a temp file and a rename.
func SaveBase(path string, f StateFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sync-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
