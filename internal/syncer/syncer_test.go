package syncer

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/match"
	"github.com/nexusriot/s3duck-tui/internal/model"
)

var syncBase = time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)

func entry(rel string, size int64, offset time.Duration) model.SyncEntry {
	return model.SyncEntry{Rel: rel, Size: size, Mod: syncBase.Add(offset)}
}

func opKeys(ops []Op) []string {
	out := make([]string, 0, len(ops))
	for _, o := range ops {
		out = append(out, o.Kind.String()+":"+o.Rel)
	}
	return out
}

func TestPlanSync(t *testing.T) {
	t.Run("missing at destination is a create", func(t *testing.T) {
		ops := Plan(
			[]model.SyncEntry{entry("a.txt", 10, 0), entry("dir/b.txt", 20, 0)},
			nil, false,
		)
		want := []string{"create:a.txt", "create:dir/b.txt"}
		if got := opKeys(ops); !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
		if st := Summarize(ops); st.Bytes != 30 || st.Creates != 2 {
			t.Errorf("got %+v, want 2 creates / 30 bytes", st)
		}
	})

	t.Run("identical size and mtime is skipped", func(t *testing.T) {
		src := []model.SyncEntry{entry("a.txt", 10, 0)}
		dst := []model.SyncEntry{entry("a.txt", 10, 0)}
		if ops := Plan(src, dst, false); len(ops) != 0 {
			t.Errorf("got %v, want no ops", opKeys(ops))
		}
	})

	t.Run("differing size is an update in either direction", func(t *testing.T) {
		// Larger at the source...
		ops := Plan(
			[]model.SyncEntry{entry("a.txt", 20, 0)},
			[]model.SyncEntry{entry("a.txt", 10, 0)}, false,
		)
		if got := opKeys(ops); !reflect.DeepEqual(got, []string{"update:a.txt"}) {
			t.Fatalf("got %v, want update", got)
		}
		if ops[0].Bytes != 20 {
			t.Errorf("bytes = %d, want the source size 20", ops[0].Bytes)
		}
		// ...and smaller. A shrinking file must still be re-transferred.
		ops = Plan(
			[]model.SyncEntry{entry("a.txt", 5, 0)},
			[]model.SyncEntry{entry("a.txt", 10, 0)}, false,
		)
		if got := opKeys(ops); !reflect.DeepEqual(got, []string{"update:a.txt"}) {
			t.Errorf("got %v, want update", got)
		}
	})

	t.Run("same size but newer source is an update", func(t *testing.T) {
		ops := Plan(
			[]model.SyncEntry{entry("a.txt", 10, time.Hour)},
			[]model.SyncEntry{entry("a.txt", 10, 0)}, false,
		)
		if got := opKeys(ops); !reflect.DeepEqual(got, []string{"update:a.txt"}) {
			t.Errorf("got %v, want update", got)
		}
		if ops[0].Reason != "source is newer" {
			t.Errorf("reason = %q", ops[0].Reason)
		}
	})

	t.Run("older source is not re-transferred", func(t *testing.T) {
		ops := Plan(
			[]model.SyncEntry{entry("a.txt", 10, -time.Hour)},
			[]model.SyncEntry{entry("a.txt", 10, 0)}, false,
		)
		if len(ops) != 0 {
			t.Errorf("got %v, want no ops", opKeys(ops))
		}
	})

	t.Run("sub-tolerance skew does not trigger a transfer", func(t *testing.T) {
		ops := Plan(
			[]model.SyncEntry{entry("a.txt", 10, ModTolerance-time.Millisecond)},
			[]model.SyncEntry{entry("a.txt", 10, 0)}, false,
		)
		if len(ops) != 0 {
			t.Errorf("got %v, want no ops within tolerance", opKeys(ops))
		}
	})

	t.Run("a zero mtime on either side falls back to size only", func(t *testing.T) {
		src := []model.SyncEntry{{Rel: "a.txt", Size: 10}}
		dst := []model.SyncEntry{entry("a.txt", 10, -time.Hour)}
		if ops := Plan(src, dst, false); len(ops) != 0 {
			t.Errorf("got %v, want no ops when a timestamp is unknown", opKeys(ops))
		}
	})

	t.Run("extraneous destination files are only deleted when asked", func(t *testing.T) {
		src := []model.SyncEntry{entry("a.txt", 10, 0)}
		dst := []model.SyncEntry{entry("a.txt", 10, 0), entry("stale.txt", 99, 0)}

		if ops := Plan(src, dst, false); len(ops) != 0 {
			t.Errorf("got %v, want no ops without the delete flag", opKeys(ops))
		}

		ops := Plan(src, dst, true)
		if got := opKeys(ops); !reflect.DeepEqual(got, []string{"delete:stale.txt"}) {
			t.Fatalf("got %v, want delete:stale.txt", got)
		}
		if ops[0].Bytes != 0 {
			t.Errorf("a delete must not count toward transfer bytes, got %d", ops[0].Bytes)
		}
	})

	t.Run("ordering is creates then updates then deletes, each by path", func(t *testing.T) {
		src := []model.SyncEntry{
			entry("z-new.txt", 1, 0),
			entry("a-new.txt", 1, 0),
			entry("z-changed.txt", 2, 0),
			entry("a-changed.txt", 2, 0),
		}
		dst := []model.SyncEntry{
			entry("z-changed.txt", 9, 0),
			entry("a-changed.txt", 9, 0),
			entry("z-gone.txt", 1, 0),
			entry("a-gone.txt", 1, 0),
		}
		want := []string{
			"create:a-new.txt", "create:z-new.txt",
			"update:a-changed.txt", "update:z-changed.txt",
			"delete:a-gone.txt", "delete:z-gone.txt",
		}
		if got := opKeys(Plan(src, dst, true)); !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("empty source with delete clears the destination", func(t *testing.T) {
		dst := []model.SyncEntry{entry("a.txt", 1, 0), entry("b.txt", 1, 0)}
		st := Summarize(Plan(nil, dst, true))
		if st.Deletes != 2 || st.Creates != 0 || st.Updates != 0 {
			t.Errorf("got %+v, want 2 deletes", st)
		}
	})
}

func TestSyncPlanText(t *testing.T) {
	t.Run("empty plan says so and offers nothing", func(t *testing.T) {
		got := PlanText(Upload, "/tmp/x", "bucket/pre/", nil, 10)
		if !strings.Contains(got, "Already in sync") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("totals and direction are stated", func(t *testing.T) {
		ops := []Op{
			{Kind: Create, Rel: "a.txt", Bytes: 1024},
			{Kind: Update, Rel: "b.txt", Bytes: 1024, Reason: "source is newer"},
			{Kind: Delete, Rel: "c.txt"},
		}
		got := PlanText(Download, "/tmp/x", "bucket/pre/", ops, 10)
		for _, want := range []string{"remote → local", "1 create, 1 update, 1 delete", "2.0 KiB", "source is newer", "/tmp/x", "bucket/pre/"} {
			if !strings.Contains(got, want) {
				t.Errorf("plan missing %q:\n%s", want, got)
			}
		}
	})

	t.Run("long plans are truncated with a count", func(t *testing.T) {
		var ops []Op
		for i := 0; i < 25; i++ {
			ops = append(ops, Op{Kind: Create, Rel: string(rune('a'+i)) + ".txt", Bytes: 1})
		}
		got := PlanText(Upload, "/tmp/x", "bucket/", ops, 10)
		if !strings.Contains(got, "...and 15 more") {
			t.Errorf("expected truncation note:\n%s", got)
		}
	})
}

func TestSummarizeSync(t *testing.T) {
	ops := []Op{
		{Kind: Create, Bytes: 100},
		{Kind: Create, Bytes: 200},
		{Kind: Update, Bytes: 50},
		{Kind: Delete},
	}
	want := Stats{Creates: 2, Updates: 1, Deletes: 1, Bytes: 350}
	if got := Summarize(ops); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := Summarize(nil); got != (Stats{}) {
		t.Errorf("got %+v, want zero", got)
	}
}

func TestSyncDirectionString(t *testing.T) {
	if Upload.String() != "local → remote" || Download.String() != "remote → local" {
		t.Errorf("unexpected direction labels: %q / %q", Upload, Download)
	}
}

func obj(name string) *model.Object {
	n := name
	return &model.Object{Key: &n, Ot: model.Bucket}
}

func TestSyncDirectionLabelsMatchConstants(t *testing.T) {
	// The dropdown index IS the direction, so the two must stay in lockstep.
	labels := DirectionLabels()
	if len(labels) != 4 {
		t.Fatalf("got %d labels, want 4", len(labels))
	}
	for dir, want := range map[Direction]string{
		Upload:   "upload",
		Download: "download",
		Remote:   "remote → remote",
		Both:     "two-way",
	} {
		if !strings.Contains(labels[int(dir)], want) {
			t.Errorf("labels[%d] = %q, want it to mention %q", int(dir), labels[int(dir)], want)
		}
	}
	if Remote.String() != "remote → remote" {
		t.Errorf("Remote.String() = %q", Remote)
	}
}

func TestSyncSpecLabels(t *testing.T) {
	t.Run("upload reads local as source", func(t *testing.T) {
		s := Spec{Dir: Upload, LocalDir: "/tmp/x", DstBucket: obj("b"), DstPrefix: "pre/"}
		if got := s.SrcLabel(); got != "/tmp/x" {
			t.Errorf("src = %q", got)
		}
		if got := s.DstLabel(); got != "b/pre/" {
			t.Errorf("dst = %q", got)
		}
	})

	t.Run("download reverses them", func(t *testing.T) {
		s := Spec{Dir: Download, LocalDir: "/tmp/x", SrcBucket: obj("b"), SrcPrefix: "pre/"}
		if got := s.SrcLabel(); got != "b/pre/" {
			t.Errorf("src = %q", got)
		}
		if got := s.DstLabel(); got != "/tmp/x" {
			t.Errorf("dst = %q", got)
		}
	})

	t.Run("remote uses both buckets and never the local dir", func(t *testing.T) {
		s := Spec{Dir: Remote, LocalDir: "/ignored",
			SrcBucket: obj("src"), SrcPrefix: "a/", DstBucket: obj("dst"), DstPrefix: "b/"}
		if got := s.SrcLabel(); got != "src/a/" {
			t.Errorf("src = %q", got)
		}
		if got := s.DstLabel(); got != "dst/b/" {
			t.Errorf("dst = %q", got)
		}
	})

	t.Run("a nil bucket degrades instead of panicking", func(t *testing.T) {
		s := Spec{Dir: Remote}
		if got := s.SrcLabel(); got != "(no bucket)" {
			t.Errorf("src = %q", got)
		}
	})
}

func TestComparePlanText(t *testing.T) {
	t.Run("identical sides say so", func(t *testing.T) {
		got := ComparePlanText("a/", "b/", nil, 10)
		if !strings.Contains(got, "Identical") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("kinds are re-worded for a comparison", func(t *testing.T) {
		ops := []Op{
			{Kind: Create, Rel: "onlyleft.txt"},
			{Kind: Update, Rel: "both.txt", Reason: "size 1 B → 2 B"},
			{Kind: Delete, Rel: "onlyright.txt"},
		}
		got := ComparePlanText("bucketA/x/", "bucketB/y/", ops, 10)
		for _, want := range []string{
			"bucketA/x/", "bucketB/y/",
			"1 only on the left, 1 differing, 1 only on the right",
			"left-only", "differs", "right-only",
			"size 1 B → 2 B",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("compare output missing %q:\n%s", want, got)
			}
		}
		// Sync verbs must not leak into a read-only comparison.
		for _, unwanted := range []string{"create ", "delete "} {
			if strings.Contains(got, unwanted) {
				t.Errorf("comparison should not use the verb %q:\n%s", unwanted, got)
			}
		}
	})

	t.Run("states that only names and sizes were compared", func(t *testing.T) {
		got := ComparePlanText("a", "b", []Op{{Kind: Create, Rel: "x"}}, 10)
		if !strings.Contains(got, "contents are not read") {
			t.Errorf("the comparison must disclose its limits:\n%s", got)
		}
	})

	t.Run("long comparisons truncate", func(t *testing.T) {
		var ops []Op
		for i := 0; i < 30; i++ {
			ops = append(ops, Op{Kind: Create, Rel: fmt.Sprintf("f%02d", i)})
		}
		if got := ComparePlanText("a", "b", ops, 10); !strings.Contains(got, "...and 20 more") {
			t.Errorf("expected truncation:\n%s", got)
		}
	})
}

func TestCompareLabel(t *testing.T) {
	cases := map[OpKind]string{
		Create: "left-only",
		Update: "differs",
		Delete: "right-only",
	}
	for k, want := range cases {
		if got := CompareLabel(k); got != want {
			t.Errorf("CompareLabel(%v) = %q, want %q", k, got, want)
		}
	}
}

func TestRemoteLabel(t *testing.T) {
	if got := RemoteLabel(obj("b"), "p/"); got != "b/p/" {
		t.Errorf("got %q", got)
	}
	if got := RemoteLabel(obj("b"), ""); got != "b/" {
		t.Errorf("bucket root should render as b/, got %q", got)
	}
	if got := RemoteLabel(nil, "p/"); got != "(no bucket)" {
		t.Errorf("got %q", got)
	}
}

func TestSyncPlanTextUsesFromTo(t *testing.T) {
	// The plan header must name both sides generically — with a remote→remote
	// run there is no "local" side to label.
	got := PlanText(Remote, "src/a/", "dst/b/", []Op{{Kind: Create, Rel: "x", Bytes: 1}}, 10)
	for _, want := range []string{"remote → remote", "from: src/a/", "to:   dst/b/"} {
		if !strings.Contains(got, want) {
			t.Errorf("plan missing %q:\n%s", want, got)
		}
	}
}

func TestPrefixesOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"data/", "mirror/", false},
		{"data/", "data/", true},
		{"", "mirror/", true},
		{"mirror/", "", true},
		{"data/", "data/sub/", true},
		{"data/sub/", "data/", true},
		// A shared name prefix that is not a shared path prefix still overlaps
		// under HasPrefix ("data" vs "data2/") — but normalized prefixes always
		// end in "/" (or are empty), so "data2/" does not start with "data/".
		{"data/", "data2/", false},
	}
	for _, c := range cases {
		if got := PrefixesOverlap(c.a, c.b); got != c.want {
			t.Errorf("PrefixesOverlap(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestParseExcludes(t *testing.T) {
	got := ParseExcludes(" .git , *.tmp ,, node_modules ")
	want := []string{".git", "*.tmp", "node_modules"}
	if len(got) != len(want) {
		t.Fatalf("ParseExcludes = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ParseExcludes[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if ParseExcludes("") != nil {
		t.Error("an empty field should produce no patterns")
	}
}

func TestApplyExcludes(t *testing.T) {
	entries := []model.SyncEntry{
		{Rel: "src/main.go", Size: 1},
		{Rel: ".git/config", Size: 2},
		{Rel: "node_modules/pkg/index.js", Size: 3},
		{Rel: "build/out.bin", Size: 4},
		{Rel: "notes.tmp", Size: 5},
		{Rel: "README.md", Size: 6},
	}
	got := ApplyExcludes(entries, []string{".git", "node_modules", "*.tmp", "re:^build/"})
	if len(got) != 2 {
		t.Fatalf("kept %d entries (%v), want src/main.go and README.md", len(got), got)
	}
	kept := map[string]bool{got[0].Rel: true, got[1].Rel: true}
	if !kept["src/main.go"] || !kept["README.md"] {
		t.Errorf("wrong entries kept: %v", got)
	}
	// No patterns: the slice is returned untouched, not copied and filtered.
	if len(ApplyExcludes(entries, nil)) != len(entries) {
		t.Error("no patterns must keep everything")
	}
}

func TestCommonRels(t *testing.T) {
	src := []model.SyncEntry{{Rel: "b"}, {Rel: "a"}, {Rel: "only-src"}}
	dst := []model.SyncEntry{{Rel: "a"}, {Rel: "b"}, {Rel: "only-dst"}}
	got := CommonRels(src, dst)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("CommonRels = %v, want [a b]", got)
	}
	if CommonRels(src, nil) != nil {
		t.Error("no destination means nothing in common")
	}
	// A size difference already decides the path: no checksum is fetched.
	sized := CommonRels([]model.SyncEntry{{Rel: "same", Size: 3}, {Rel: "grew", Size: 4}},
		[]model.SyncEntry{{Rel: "same", Size: 3}, {Rel: "grew", Size: 3}})
	if len(sized) != 1 || sized[0] != "same" {
		t.Errorf("CommonRels with a size change = %v, want [same]", sized)
	}
}

func TestPlanSyncChecksumComparison(t *testing.T) {
	// Same size, same mtime, different content: the case size+mtime provably
	// cannot see, and the reason the checksum mode exists.
	now := time.Now()
	src := []model.SyncEntry{{Rel: "a", Size: 10, Mod: now, Sum: "CRC32C:AAA"}}
	dst := []model.SyncEntry{{Rel: "a", Size: 10, Mod: now, Sum: "CRC32C:BBB"}}
	ops := Plan(src, dst, false)
	if len(ops) != 1 || ops[0].Kind != Update {
		t.Fatalf("differing checksums should plan one update, got %+v", ops)
	}
	if !strings.Contains(ops[0].Reason, "content differs") {
		t.Errorf("reason = %q, want it to name the content difference", ops[0].Reason)
	}

	// Equal checksums win over a newer source mtime: this is what stops an
	// upload sync straight after a download sync from re-sending everything.
	src = []model.SyncEntry{{Rel: "a", Size: 10, Mod: now.Add(time.Hour), Sum: "CRC32C:AAA"}}
	dst = []model.SyncEntry{{Rel: "a", Size: 10, Mod: now, Sum: "CRC32C:AAA"}}
	if ops := Plan(src, dst, false); len(ops) != 0 {
		t.Errorf("equal checksums should plan nothing, got %+v", ops)
	}

	// Different algorithms are not comparable, so the old rule decides.
	src = []model.SyncEntry{{Rel: "a", Size: 10, Mod: now.Add(time.Hour), Sum: "SHA256:AAA"}}
	dst = []model.SyncEntry{{Rel: "a", Size: 10, Mod: now, Sum: "CRC32C:BBB"}}
	ops = Plan(src, dst, false)
	if len(ops) != 1 || ops[0].Reason != "source is newer" {
		t.Errorf("incomparable sums should fall back to size+mtime, got %+v", ops)
	}

	// A sum on one side only is not a comparison either.
	src = []model.SyncEntry{{Rel: "a", Size: 10, Mod: now, Sum: "CRC32C:AAA"}}
	dst = []model.SyncEntry{{Rel: "a", Size: 10, Mod: now}}
	if ops := Plan(src, dst, false); len(ops) != 0 {
		t.Errorf("one-sided sum should leave the old rule in charge, got %+v", ops)
	}
}

func TestDropUnder(t *testing.T) {
	entries := []model.SyncEntry{{Rel: "photos"}, {Rel: "photos/a.jpg"}, {Rel: "photos2/b.jpg"}, {Rel: "keep.txt"}}
	got := DropUnder(entries, []string{"photos"})
	var rels []string
	for _, e := range got {
		rels = append(rels, e.Rel)
	}
	// "photos2/" merely shares a name prefix and must survive.
	if strings.Join(rels, ",") != "photos2/b.jpg,keep.txt" {
		t.Errorf("DropUnder = %v, want [photos2/b.jpg keep.txt]", rels)
	}
	if len(DropUnder(entries, nil)) != len(entries) {
		t.Error("no paths must drop nothing")
	}
}

func TestDropTrashLeavesASyncRootedInTheTrash(t *testing.T) {
	const trash = ".s3duck-trash/"
	entries := []model.SyncEntry{{Rel: "docs/a.txt"}, {Rel: "keep.txt"}}
	// A side whose prefix is itself inside the trash is the trash being
	// synced on purpose; filtering emptied it, and delete-extraneous then
	// planned deleting everything at the destination.
	if got := DropTrash(entries, trash+"20261021-101010/", trash); len(got) != 2 {
		t.Errorf("a sync rooted in the trash lost %d entries", 2-len(got))
	}
	// At the bucket root the trash folder itself is still dropped.
	mixed := []model.SyncEntry{{Rel: trash + "20261021-101010/x"}, {Rel: "keep.txt"}}
	if got := DropTrash(mixed, "", trash); len(got) != 1 || got[0].Rel != "keep.txt" {
		t.Errorf("DropTrash at the root = %v, want only keep.txt", got)
	}
}

func TestExcludedMatchesTopLevelDirectory(t *testing.T) {
	ms := []match.Matcher{match.Must("re:^build/$")}
	if !Excluded("build/out.bin", ms) {
		t.Error(`"re:^build/$" must exclude the top-level build/ tree`)
	}
	if Excluded("build", ms) {
		t.Error(`a FILE named build is not the directory "build/"`)
	}
}

// A planned create or update carries the source's ETag, so a download pins
// to the listed version without asking for it with a HEAD.
func TestPlanCarriesSourceETag(t *testing.T) {
	src := []model.SyncEntry{{Rel: "new", Size: 1, ETag: "e1"}, {Rel: "grown", Size: 5, ETag: "e2"}}
	dst := []model.SyncEntry{{Rel: "grown", Size: 4}}
	plan := Plan(src, dst, false)
	got := map[string]string{}
	for _, op := range plan {
		got[op.Rel] = op.ETag
	}
	if got["new"] != "e1" || got["grown"] != "e2" {
		t.Errorf("plan ETags = %v", got)
	}
}
