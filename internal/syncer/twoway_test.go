package syncer

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

var twT0 = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func le(rel string, size int64, mod time.Duration) model.SyncEntry {
	return model.SyncEntry{Rel: rel, Size: size, Mod: twT0.Add(mod)}
}

func re(rel string, size int64, mod time.Duration, etag string) model.SyncEntry {
	return model.SyncEntry{Rel: rel, Size: size, Mod: twT0.Add(mod), ETag: etag}
}

func baseOf(l, r model.SyncEntry) BaseEntry {
	return BaseEntry{LSize: l.Size, LMod: l.Mod, RSize: r.Size, RMod: r.Mod, RETag: r.ETag}
}

func twLabels(p TwoWayPlan) []string {
	var out []string
	for _, op := range p.Ops {
		out = append(out, op.Label())
	}
	for _, c := range p.Conflicts {
		out = append(out, "conflict "+c.Rel)
	}
	sort.Strings(out)
	return out
}

func eq(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestTwoWayFirstRun(t *testing.T) {
	local := []model.SyncEntry{le("both-same", 5, 0), le("both-diff", 5, 0), le("local-only", 1, 0)}
	remote := []model.SyncEntry{re("both-same", 5, time.Hour, "e1"), re("both-diff", 6, 0, "e2"), re("remote-only", 2, 0, "e3")}
	p := PlanTwoWay(local, remote, nil, ConflictSkip, true)
	if !p.FirstRun {
		t.Error("not a first run")
	}
	// Nothing is ever deleted on a first run, even with deletions on.
	eq(t, twLabels(p), "upload local-only", "download remote-only", "conflict both-diff")

	// With checksums, equal sizes are no longer taken on trust.
	local[0].Sum, remote[0].Sum = "CRC32C:a", "CRC32C:b"
	p = PlanTwoWay(local, remote, nil, ConflictSkip, true)
	eq(t, twLabels(p), "upload local-only", "download remote-only", "conflict both-diff", "conflict both-same")
}

func TestTwoWayWithHistory(t *testing.T) {
	l0, r0 := le("f", 10, 0), re("f", 10, 0, "e0")
	base := Base{}
	for _, rel := range []string{"unchanged", "edit-local", "edit-remote", "del-local", "del-remote", "both-edit", "edit-del", "gone"} {
		l, r := l0, r0
		l.Rel, r.Rel = rel, rel
		base[rel] = baseOf(l, r)
	}
	local := []model.SyncEntry{
		le("unchanged", 10, 0),
		le("edit-local", 12, time.Hour),
		le("edit-remote", 10, 0),
		le("del-remote", 10, 0),
		le("both-edit", 11, time.Hour),
		le("edit-del", 13, time.Hour),
	}
	remote := []model.SyncEntry{
		re("unchanged", 10, 0, "e0"),
		re("edit-local", 10, 0, "e0"),
		re("edit-remote", 10, 0, "NEW"), // same size and time, new ETag
		re("del-local", 10, 0, "e0"),
		re("both-edit", 14, time.Hour, "e9"),
	}
	p := PlanTwoWay(local, remote, base, ConflictSkip, true)
	eq(t, twLabels(p),
		"upload edit-local", "download edit-remote", "delete remote del-local", "delete local del-remote",
		"conflict both-edit", "conflict edit-del")

	// Deletions off: the surviving copy is restored instead.
	p = PlanTwoWay(local, remote, base, ConflictSkip, false)
	eq(t, twLabels(p),
		"upload edit-local", "download edit-remote", "download del-local", "upload del-remote",
		"conflict both-edit", "conflict edit-del")
}

func TestTwoWayConflictPolicies(t *testing.T) {
	l0, r0 := le("x", 1, 0), re("x", 1, 0, "e")
	base := Base{"x": baseOf(l0, r0), "y": baseOf(l0, r0)}
	local := []model.SyncEntry{le("x", 2, 2*time.Hour), le("y", 3, time.Hour)} // y deleted remotely
	remote := []model.SyncEntry{re("x", 3, time.Hour, "f")}

	eq(t, twLabels(PlanTwoWay(local, remote, base, ConflictNewer, true)), "upload x", "upload y")
	eq(t, twLabels(PlanTwoWay(local, remote, base, ConflictLocal, true)), "upload x", "upload y")
	eq(t, twLabels(PlanTwoWay(local, remote, base, ConflictRemote, true)), "download x", "delete local y")
	// Remote wins, but deletions are off: y cannot be deleted, so it stays a conflict.
	eq(t, twLabels(PlanTwoWay(local, remote, base, ConflictRemote, false)), "download x", "conflict y")

	// Same time on both sides: "newer wins" cannot choose.
	tie := []model.SyncEntry{le("x", 2, time.Hour)}
	p := PlanTwoWay(tie, remote, Base{"x": baseOf(l0, r0)}, ConflictNewer, true)
	if len(p.Conflicts) != 1 || !strings.Contains(p.Conflicts[0].Reason, "same modification time") {
		t.Errorf("tie: %+v", p)
	}
}

func TestTwoWaySameEditOnBothSidesIsNotAConflict(t *testing.T) {
	l0, r0 := le("x", 1, 0), re("x", 1, 0, "e")
	l, r := le("x", 5, time.Hour), re("x", 5, time.Hour, "f")
	l.Sum, r.Sum = "SHA256:z", "SHA256:z"
	p := PlanTwoWay([]model.SyncEntry{l}, []model.SyncEntry{r}, Base{"x": baseOf(l0, r0)}, ConflictSkip, true)
	if len(p.Ops) != 0 || len(p.Conflicts) != 0 {
		t.Errorf("%+v", p)
	}
}

func TestNextBaseRecordsOnlyWhatIsVerified(t *testing.T) {
	old := Base{
		"up":       {LSize: 1, RSize: 1},
		"failed":   {LSize: 1, RSize: 1},
		"conflict": {LSize: 1, RSize: 1},
		"deleted":  {LSize: 1, RSize: 1},
		"moved":    {LSize: 1, RSize: 1},
	}
	plan := TwoWayPlan{
		Ops: []TwoWayOp{
			{Op{Kind: Update, Rel: "up", Bytes: 2}, Upload},
			{Op{Kind: Update, Rel: "failed", Bytes: 2}, Upload},
			{Op{Kind: Delete, Rel: "deleted"}, Upload},
			{Op{Kind: Update, Rel: "moved", Bytes: 2}, Upload},
			{Op{Kind: Create, Rel: "new", Bytes: 3}, Download},
		},
		Conflicts: []Conflict{{Rel: "conflict"}},
	}
	scanL := EntryMap([]model.SyncEntry{le("up", 2, time.Hour), le("failed", 2, time.Hour), le("conflict", 4, 0), le("moved", 2, time.Hour), le("steady", 7, 0)})
	scanR := EntryMap([]model.SyncEntry{re("up", 1, 0, "a"), re("failed", 1, 0, "b"), re("conflict", 5, 0, "c"), re("deleted", 1, 0, "d"), re("moved", 1, 0, "m"), re("new", 3, 0, "n"), re("steady", 7, 0, "s")})
	nowL := EntryMap([]model.SyncEntry{le("up", 2, time.Hour), le("failed", 2, time.Hour), le("conflict", 4, 0),
		le("moved", 9, 3*time.Hour), // edited while it was being uploaded
		le("new", 3, 5*time.Hour), le("steady", 7, 0)})
	nowR := EntryMap([]model.SyncEntry{re("up", 2, 2*time.Hour, "a2"), re("failed", 1, 0, "b"), re("conflict", 5, 0, "c"),
		re("moved", 2, 2*time.Hour, "m2"), re("new", 3, 0, "n"), re("steady", 7, 0, "s")})
	done := func(rel string) bool { return rel != "failed" }

	next := NextBase(old, plan, scanL, scanR, nowL, nowR, done)
	if b := next["up"]; b.LSize != 2 || b.RETag != "a2" {
		t.Errorf("up: %+v", b)
	}
	if next["failed"] != old["failed"] || next["conflict"] != old["conflict"] || next["moved"] != old["moved"] {
		t.Error("a failed, conflicting or moving path lost its old base")
	}
	if _, ok := next["deleted"]; ok {
		t.Error("a path gone from both sides is still recorded")
	}
	if b := next["new"]; b.RSize != 3 || b.LSize != 3 {
		t.Errorf("new: %+v", b)
	}
	if b := next["steady"]; b.LSize != 7 || b.RETag != "s" {
		t.Errorf("steady: %+v", b)
	}
}

func TestTwoWayStateRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	p1 := StatePath(home, "prod", "/data/a", "b/x/")
	if p1 == StatePath(home, "prod", "/data/a", "b/y/") || p1 == StatePath(home, "dev", "/data/a", "b/x/") {
		t.Error("two pairs share a state file")
	}
	if b, err := LoadBase(p1); err != nil || b != nil {
		t.Fatalf("missing state: %v %v", b, err)
	}
	want := Base{"k": {LSize: 1, RSize: 1, RETag: "e", LMod: twT0, RMod: twT0}}
	if err := SaveBase(p1, StateFile{Entries: want}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadBase(p1)
	if err != nil || len(got) != 1 || got["k"] != want["k"] {
		t.Errorf("round trip: %+v %v", got, err)
	}
	if err := os.WriteFile(p1, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBase(p1); err == nil {
		t.Error("a broken state file read as a first run")
	}
}

func TestTwoWayPlanText(t *testing.T) {
	p := TwoWayPlan{FirstRun: true}
	if text := TwoWayPlanText("/l", "b/p/", p, 10); !strings.Contains(text, "First two-way run") || !strings.Contains(text, "Already in sync") {
		t.Errorf("%s", text)
	}
	p = TwoWayPlan{
		Ops:       []TwoWayOp{{Op{Kind: Create, Rel: "a", Bytes: 1024, Reason: "new locally"}, Upload}},
		Conflicts: []Conflict{{Rel: "c", Reason: "changed on both sides"}},
	}
	text := TwoWayPlanText("/l", "b/p/", p, 10)
	for _, w := range []string{"1 upload, 0 download", "1.0 KiB", "upload a", "! c  (changed on both sides)", "1 conflict(s) left alone"} {
		if !strings.Contains(text, w) {
			t.Errorf("plan lacks %q:\n%s", w, text)
		}
	}
}
