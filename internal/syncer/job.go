package syncer

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/match"
	"github.com/nexusriot/s3duck-tui/internal/model"
)

// directionNames are the directions' names in a saved job and on the
// command line, in Direction order.
var directionNames = []string{"upload", "download", "remote", "two-way"}

// Name is the direction as a saved job spells it.
func (d Direction) Name() string {
	if int(d) < 0 || int(d) >= len(directionNames) {
		return directionNames[0]
	}
	return directionNames[d]
}

// ParseDirection reads a saved job's direction.
func ParseDirection(s string) (Direction, error) {
	for i, n := range directionNames {
		if strings.EqualFold(s, n) {
			return Direction(i), nil
		}
	}
	return Upload, fmt.Errorf("direction %q: want %s", s, strings.Join(directionNames, ", "))
}

// policyNames are the conflict policies' names, in ConflictPolicy order.
var policyNames = []string{"leave", "newer", "local", "remote"}

// Name is the policy as a saved job and --conflicts spell it.
func (p ConflictPolicy) Name() string {
	if int(p) < 0 || int(p) >= len(policyNames) {
		return policyNames[0]
	}
	return policyNames[p]
}

// ParseConflictPolicy reads a policy name; "" is the default, leave.
func ParseConflictPolicy(s string) (ConflictPolicy, error) {
	if s == "" {
		return ConflictSkip, nil
	}
	for i, n := range policyNames {
		if strings.EqualFold(s, n) {
			return ConflictPolicy(i), nil
		}
	}
	return ConflictSkip, fmt.Errorf("conflict policy %q: want %s", s, strings.Join(policyNames, ", "))
}

// Validate checks a spec before anything is listed: the sides the direction
// needs are there, every exclude pattern compiles (a broken one must stop the
// run, not quietly match nothing — an exclude is often what keeps a
// delete-extraneous sync away from a path), and a same-bucket remote copy
// does not overlap itself.
func (s Spec) Validate() error {
	for _, p := range s.Exclude {
		if c := match.FirstPredicate(p); c != "" {
			return fmt.Errorf("exclude pattern %q: excludes match names only, not conditions such as %s (write re:%s to mean the text)", p, c, regexp.QuoteMeta(c))
		}
		if _, err := match.New(p); err != nil {
			return fmt.Errorf("exclude pattern %q: %w", p, err)
		}
	}
	named := func(b *model.Object) bool { return b != nil && b.Key != nil && *b.Key != "" }
	switch s.Dir {
	case Upload, Both:
		if s.LocalDir == "" {
			return fmt.Errorf("local directory is required")
		}
		if !named(s.DstBucket) {
			return fmt.Errorf("a bucket is required")
		}
	case Download:
		if s.LocalDir == "" {
			return fmt.Errorf("local directory is required")
		}
		if !named(s.SrcBucket) {
			return fmt.Errorf("a bucket is required")
		}
	case Remote:
		if !named(s.SrcBucket) || !named(s.DstBucket) {
			return fmt.Errorf("a source and a destination bucket are required")
		}
		if *s.SrcBucket.Key == *s.DstBucket.Key && PrefixesOverlap(s.SrcPrefix, s.DstPrefix) {
			return fmt.Errorf("source and destination prefixes overlap in the same bucket")
		}
	default:
		return fmt.Errorf("unknown direction %d", s.Dir)
	}
	return nil
}

// ExpandHome expands a leading "~" in a typed or saved directory.
func ExpandHome(dir, home string) string {
	if dir == "~" {
		return home
	}
	if strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, "~"+string(os.PathSeparator)) {
		return filepath.Join(home, dir[2:])
	}
	return dir
}

// JobSpec builds the spec a saved job describes. trash is the profile's
// safe-delete prefix ("" when off), which sync never touches.
func JobSpec(j config.SyncJob, home, trash string) (Spec, error) {
	dir, err := ParseDirection(j.Direction)
	if err != nil {
		return Spec{}, err
	}
	policy, err := ParseConflictPolicy(j.Conflicts)
	if err != nil {
		return Spec{}, err
	}
	local := strings.TrimSuffix(ExpandHome(strings.TrimSpace(j.Local), home), string(os.PathSeparator))
	here := model.BucketObject(j.Bucket)
	prefix := model.NormalizeTypedPrefix(j.Prefix)
	spec := Spec{Dir: dir, LocalDir: local, Del: j.Delete, Checksum: j.Checksum,
		Exclude: append([]string(nil), j.Exclude...), Trash: trash, Conflicts: policy}
	switch dir {
	case Upload, Both:
		spec.DstBucket, spec.DstPrefix = here, prefix
	case Download:
		spec.SrcBucket, spec.SrcPrefix = here, prefix
	case Remote:
		spec.SrcBucket, spec.SrcPrefix = here, prefix
		spec.DstBucket, spec.DstPrefix = model.BucketObject(j.DstBucket), model.NormalizeTypedPrefix(j.DstPrefix)
	}
	if j.Bucket == "" {
		return spec, fmt.Errorf("job %q names no bucket", j.Name)
	}
	return spec, spec.Validate()
}

// Job is the saved form of a spec, under name. The inverse of JobSpec.
func Job(name string, s Spec) config.SyncJob {
	j := config.SyncJob{Name: name, Direction: s.Dir.Name(), Local: s.LocalDir, Delete: s.Del,
		Checksum: s.Checksum, Exclude: append([]string(nil), s.Exclude...)}
	key := func(b *model.Object) string {
		if b == nil || b.Key == nil {
			return ""
		}
		return *b.Key
	}
	switch s.Dir {
	case Upload, Both:
		j.Bucket, j.Prefix = key(s.DstBucket), s.DstPrefix
	case Download:
		j.Bucket, j.Prefix = key(s.SrcBucket), s.SrcPrefix
	case Remote:
		j.Bucket, j.Prefix = key(s.SrcBucket), s.SrcPrefix
		j.DstBucket, j.DstPrefix = key(s.DstBucket), s.DstPrefix
	}
	if s.Dir == Both && s.Conflicts != ConflictSkip {
		j.Conflicts = s.Conflicts.Name()
	}
	return j
}

// FindJob returns the job called name.
func FindJob(jobs []config.SyncJob, name string) (config.SyncJob, bool) {
	for _, j := range jobs {
		if j.Name == name {
			return j, true
		}
	}
	return config.SyncJob{}, false
}

// PutJob stores j, replacing a job of the same name in place. replaced says
// whether one was.
func PutJob(jobs []config.SyncJob, j config.SyncJob) (out []config.SyncJob, replaced bool) {
	out = append([]config.SyncJob(nil), jobs...)
	for i := range out {
		if out[i].Name == j.Name {
			out[i] = j
			return out, true
		}
	}
	return append(out, j), false
}

// JobLine describes a job in one line, for lists.
func JobLine(j config.SyncJob) string {
	remote := "s3://" + j.Bucket + "/" + j.Prefix
	switch j.Direction {
	case "download":
		return fmt.Sprintf("%s → %s", remote, j.Local)
	case "remote":
		return fmt.Sprintf("%s → s3://%s/%s", remote, j.DstBucket, j.DstPrefix)
	case "two-way":
		return fmt.Sprintf("%s ⇄ %s", j.Local, remote)
	default:
		return fmt.Sprintf("%s → %s", j.Local, remote)
	}
}
