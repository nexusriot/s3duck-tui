package syncer

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
)

func TestJobRoundTrip(t *testing.T) {
	specs := []Spec{
		{Dir: Upload, LocalDir: "/src", DstBucket: model.BucketObject("b"), DstPrefix: "p/", Del: true, Exclude: []string{"*.tmp"}},
		{Dir: Download, LocalDir: "/dst", SrcBucket: model.BucketObject("b"), SrcPrefix: ""},
		{Dir: Remote, SrcBucket: model.BucketObject("a"), SrcPrefix: "x/", DstBucket: model.BucketObject("b"), DstPrefix: "y/", Checksum: true},
		{Dir: Both, LocalDir: "/notes", DstBucket: model.BucketObject("b"), DstPrefix: "n/", Conflicts: ConflictNewer},
	}
	for _, s := range specs {
		j := Job("j", s)
		got, err := JobSpec(j, "/home/u", "")
		if err != nil {
			t.Fatalf("%s: %v", s.Dir.Name(), err)
		}
		if got.SrcLabel() != s.SrcLabel() || got.DstLabel() != s.DstLabel() || got.Dir != s.Dir ||
			got.Del != s.Del || got.Checksum != s.Checksum || got.Conflicts != s.Conflicts ||
			!reflect.DeepEqual(got.Exclude, append([]string(nil), s.Exclude...)) && len(s.Exclude) > 0 {
			t.Errorf("%s: %+v → %+v → %+v", s.Dir.Name(), s, j, got)
		}
	}
}

func TestJobSpecRefusesBrokenJobs(t *testing.T) {
	for _, j := range []config.SyncJob{
		{Name: "a", Direction: "sideways", Bucket: "b", Local: "/x"},
		{Name: "b", Direction: "upload", Bucket: "", Local: "/x"},
		{Name: "c", Direction: "upload", Bucket: "b"}, // no local dir
		{Name: "d", Direction: "remote", Bucket: "b", Prefix: "x/", DstBucket: "b", DstPrefix: "x/y/"},
		{Name: "e", Direction: "two-way", Bucket: "b", Local: "/x", Conflicts: "coin-toss"},
		{Name: "f", Direction: "upload", Bucket: "b", Local: "/x", Exclude: []string{"re:("}},
	} {
		if _, err := JobSpec(j, "/home/u", ""); err == nil {
			t.Errorf("job %s accepted", j.Name)
		}
	}
	s, err := JobSpec(config.SyncJob{Name: "h", Direction: "Download", Bucket: "b", Local: "~/backups/"}, "/home/u", ".trash/")
	if err != nil || s.LocalDir != "/home/u/backups" || s.Trash != ".trash/" || s.Dir != Download {
		t.Errorf("home expansion / trash: %+v %v", s, err)
	}
}

func TestPutJobReplacesByName(t *testing.T) {
	jobs, replaced := PutJob(nil, config.SyncJob{Name: "a", Direction: "upload"})
	if replaced || len(jobs) != 1 {
		t.Fatal(jobs)
	}
	next, replaced := PutJob(jobs, config.SyncJob{Name: "a", Direction: "download"})
	if !replaced || len(next) != 1 || next[0].Direction != "download" || jobs[0].Direction != "upload" {
		t.Errorf("replace: %v (original %v)", next, jobs)
	}
}

func TestNamesMatchConstants(t *testing.T) {
	for i, n := range directionNames {
		if d, err := ParseDirection(n); err != nil || d != Direction(i) || d.Name() != n {
			t.Errorf("direction %q", n)
		}
	}
	for i, n := range policyNames {
		if p, err := ParseConflictPolicy(n); err != nil || p != ConflictPolicy(i) || p.Name() != n {
			t.Errorf("policy %q", n)
		}
	}
	if len(directionNames) != len(DirectionLabels()) || len(policyNames) != len(ConflictPolicyLabels()) {
		t.Error("names and labels disagree in length")
	}
}

// Excludes only have paths to look at. A condition there is refused: read as
// text it would exclude nothing, and a delete-extraneous sync relies on it.
func TestExcludeRefusesConditions(t *testing.T) {
	err := Spec{Exclude: []string{"*.tmp", "size:>1G"}, Dir: Upload, LocalDir: "/x", DstBucket: model.BucketObject("b")}.Validate()
	if err == nil || !strings.Contains(err.Error(), "size:>1G") {
		t.Errorf("err = %v", err)
	}
}
