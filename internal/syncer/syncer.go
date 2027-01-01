package syncer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dustin/go-humanize"

	"github.com/nexusriot/s3duck-tui/internal/match"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ops"
)

// Direction is which side of the sync is the source of truth.
type Direction int

// The constant order matches the dropdown in DirectionLabels, so the
// selected index is the direction.
const (
	Upload   Direction = iota // local dir → S3 prefix
	Download                  // S3 prefix → local dir
	Remote                    // S3 prefix → S3 prefix (server-side copy)
	Both                      // local dir ⇄ S3 prefix (two-way, see twoway.go)
)

func (d Direction) String() string {
	switch d {
	case Download:
		return "remote → local"
	case Remote:
		return "remote → remote"
	case Both:
		return "local ⇄ remote"
	default:
		return "local → remote"
	}
}

// OpKind is what a planned operation does to the destination.
type OpKind int

const (
	Create OpKind = iota // not present at the destination
	Update               // present but differs
	Delete               // present at the destination only
)

func (k OpKind) String() string {
	switch k {
	case Update:
		return "update"
	case Delete:
		return "delete"
	default:
		return "create"
	}
}

// Op is one planned transfer or removal, addressed by the path relative to
// the sync roots. Bytes is what the transfer will move (0 for a delete).
type Op struct {
	Kind  OpKind
	Rel   string
	Bytes int64
	// ETag is the source entry's, when the source is remote: a download pins
	// to it (If-Match) without a HEAD to learn it.
	ETag string
	// Reason explains an update in the plan preview ("size 10 B → 12 B").
	Reason string
}

// ModTolerance absorbs clock skew and the coarser timestamp granularity of
// some filesystems and S3 backends. A source file must be newer than the
// destination by more than this before a same-size file is re-transferred.
const ModTolerance = 2 * time.Second

// Plan diffs src against dst and returns the operations that would make dst
// match src, ordered creates → updates → deletes, each group sorted by path so
// the plan is deterministic and reviewable.
//
// A file is transferred when it is missing at the destination, when the sizes
// differ, or when the sizes match but the source is more than ModTolerance
// newer. Deletes are only emitted when del is set; without it, sync never
// removes anything.
//
// When both sides carry a comparable checksum (same algorithm), that decides
// it instead: equal sums mean no transfer whatever the timestamps say, and
// different sums mean a transfer whatever the sizes say. This is what closes
// the two documented holes in size+mtime comparison — a file edited in place
// to the same length is now seen, and a download-then-upload no longer
// re-sends every file because its local mtime is newer.
func Plan(src, dst []model.SyncEntry, del bool) []Op {
	dstByRel := make(map[string]model.SyncEntry, len(dst))
	for _, e := range dst {
		dstByRel[e.Rel] = e
	}

	var creates, updates, deletes []Op
	srcSeen := make(map[string]bool, len(src))

	for _, s := range src {
		srcSeen[s.Rel] = true
		d, ok := dstByRel[s.Rel]
		if !ok {
			creates = append(creates, Op{Kind: Create, Rel: s.Rel, Bytes: s.Size, ETag: s.ETag})
			continue
		}
		// Content comparison wins when it is available on both sides.
		if sa, _ := model.SumAlgo(s.Sum); sa != "" {
			if da, _ := model.SumAlgo(d.Sum); da == sa {
				if s.Sum == d.Sum {
					continue // identical content: nothing to do
				}
				updates = append(updates, Op{
					Kind:   Update,
					Rel:    s.Rel,
					Bytes:  s.Size,
					ETag:   s.ETag,
					Reason: fmt.Sprintf("content differs (%s)", sa),
				})
				continue
			}
		}
		if s.Size != d.Size {
			updates = append(updates, Op{
				Kind:   Update,
				Rel:    s.Rel,
				Bytes:  s.Size,
				ETag:   s.ETag,
				Reason: fmt.Sprintf("size %s → %s", humanize.IBytes(uint64(d.Size)), humanize.IBytes(uint64(s.Size))),
			})
			continue
		}
		if !s.Mod.IsZero() && !d.Mod.IsZero() && s.Mod.Sub(d.Mod) > ModTolerance {
			updates = append(updates, Op{
				Kind:   Update,
				Rel:    s.Rel,
				Bytes:  s.Size,
				ETag:   s.ETag,
				Reason: "source is newer",
			})
		}
	}

	if del {
		for _, d := range dst {
			if !srcSeen[d.Rel] {
				deletes = append(deletes, Op{Kind: Delete, Rel: d.Rel})
			}
		}
	}

	byRel := func(ops []Op) {
		sort.Slice(ops, func(i, j int) bool { return ops[i].Rel < ops[j].Rel })
	}
	byRel(creates)
	byRel(updates)
	byRel(deletes)

	out := make([]Op, 0, len(creates)+len(updates)+len(deletes))
	out = append(out, creates...)
	out = append(out, updates...)
	out = append(out, deletes...)
	return out
}

// Stats is the rolled-up shape of a plan.
type Stats struct {
	Creates, Updates, Deletes int
	Bytes                     int64
}

// Summarize counts the operations by kind and totals the bytes to transfer.
func Summarize(ops []Op) Stats {
	var s Stats
	for _, op := range ops {
		switch op.Kind {
		case Create:
			s.Creates++
		case Update:
			s.Updates++
		case Delete:
			s.Deletes++
		}
		s.Bytes += op.Bytes
	}
	return s
}

// PlanText renders the dry-run plan: the totals, then up to maxRows
// operations with the reason each was selected.
func PlanText(dir Direction, srcLabel, dstLabel string, ops []Op, maxRows int) string {
	st := Summarize(ops)

	var b strings.Builder
	fmt.Fprintf(&b, "Sync %s\n", dir)
	fmt.Fprintf(&b, "  from: %s\n", srcLabel)
	fmt.Fprintf(&b, "  to:   %s\n\n", dstLabel)

	if len(ops) == 0 {
		b.WriteString("Already in sync — nothing to do.")
		return b.String()
	}

	fmt.Fprintf(&b, "%d create, %d update, %d delete  (%s to transfer)\n\n",
		st.Creates, st.Updates, st.Deletes, humanize.IBytes(uint64(st.Bytes)))

	for i, op := range ops {
		if i == maxRows {
			fmt.Fprintf(&b, "  ...and %d more\n", len(ops)-maxRows)
			break
		}
		line := fmt.Sprintf("  %-6s %s", op.Kind, op.Rel)
		if op.Reason != "" {
			line += fmt.Sprintf("  (%s)", op.Reason)
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// PlanRows is how many operations the preview lists before truncating.
const PlanRows = 40

// Spec describes one sync run: which way it goes and what the two sides
// are. Introducing it replaced a growing parameter list — the local↔remote
// flow only ever needed one bucket, but a remote↔remote run has two, and
// threading both through every function was where mistakes would live.
//
// Only the fields the direction uses are populated:
//
//	Upload    LocalDir            → DstBucket/DstPrefix
//	Download  SrcBucket/SrcPrefix → LocalDir
//	Remote    SrcBucket/SrcPrefix → DstBucket/DstPrefix
//	Both      LocalDir            ⇄ DstBucket/DstPrefix
type Spec struct {
	Dir       Direction
	LocalDir  string
	SrcBucket *model.Object
	SrcPrefix string
	DstBucket *model.Object
	DstPrefix string
	// DstModel reads the destination when it is not on the source's client
	// (the pane comparison across profiles); nil means the same client.
	DstModel *model.Model
	Del      bool
	// Checksum asks for content comparison instead of size+mtime. It costs a
	// request per remote object and a full read per local one, which is why
	// it is a choice and not the default.
	Checksum bool
	// Exclude holds glob/regex patterns (internal/match syntax) applied to both
	// sides' relative paths before the diff. Without it sync could not be
	// pointed at any real working tree: .git/, node_modules/ and *.tmp would
	// all be mirrored.
	Exclude []string
	// Trash is the profile's safe-delete prefix ("" when off), relative to
	// the bucket root. Remote entries under it are dropped from both sides:
	// it is the app's own bookkeeping, and a delete-extraneous sync of the
	// bucket root used to plan — and run, as real deletes — the removal of
	// everything in the trash.
	Trash string
	// Conflicts settles a two-way run's paths that changed on both sides.
	Conflicts ConflictPolicy
}

// PrefixesOverlap reports whether one normalized prefix contains the other
// (equality included). A same-bucket sync between overlapping prefixes is
// rejected: the source listing would include the destination's objects, so
// every run copies the destination into itself one level deeper — syncing a
// bucket root into "mirror/" produces mirror/mirror/… on the second run and
// grows without bound. Note "" (the bucket root) overlaps every prefix.
func PrefixesOverlap(a, b string) bool {
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// RemoteLabel renders a bucket+prefix pair for display.
func RemoteLabel(bucket *model.Object, prefix string) string {
	if bucket == nil || bucket.Key == nil {
		return "(no bucket)"
	}
	return fmt.Sprintf("%s/%s", *bucket.Key, prefix)
}

// srcLabel / dstLabel name the two sides of a spec for plan output.
func (s Spec) SrcLabel() string {
	if s.Dir == Upload || s.Dir == Both {
		return s.LocalDir
	}
	return RemoteLabel(s.SrcBucket, s.SrcPrefix)
}

func (s Spec) DstLabel() string {
	if s.Dir == Download {
		return s.LocalDir
	}
	return RemoteLabel(s.DstBucket, s.DstPrefix)
}

// dstModel is the client the destination is read through: its own when it has
// one (a pane comparison across profiles reads each side from its own
// account), else mdl.
func (s Spec) dstModel(mdl *model.Model) *model.Model {
	if s.DstModel != nil {
		return s.DstModel
	}
	return mdl
}

// DirectionLabels are the dropdown options, ordered to match the
// Direction constants so the selected index IS the direction.
func DirectionLabels() []string {
	return []string{
		"local → remote (upload)",
		"remote → local (download)",
		"remote → remote (bucket/prefix copy)",
		"local ⇄ remote (two-way)",
	}
}

// Collect gathers the entry lists for both sides of a spec. A missing
// local directory is fatal for an upload (nothing to send) but normal for a
// download's first run, where the transfer will create it.
func Collect(ctx context.Context, mdl *model.Model, spec Spec) (src, dst []model.SyncEntry, err error) {
	// opaque holds the local symbolic links the walk did not follow (links
	// to directories, dangling links). Their contents are unknown rather than
	// absent, so both sides' entries under them are left out below — the way
	// an exclude pattern would leave them out.
	var opaque []string
	local := func() ([]model.SyncEntry, error) {
		entries, links, err := model.WalkLocalTree(spec.LocalDir)
		if err != nil && spec.Dir == Download && os.IsNotExist(err) {
			return nil, nil
		}
		opaque = links
		return entries, err
	}

	switch spec.Dir {
	case Upload, Both:
		if src, err = local(); err != nil {
			return nil, nil, err
		}
		dst, err = mdl.ListRemoteEntries(ctx, spec.DstPrefix, spec.DstBucket)
	case Download:
		if src, err = mdl.ListRemoteEntries(ctx, spec.SrcPrefix, spec.SrcBucket); err != nil {
			return nil, nil, err
		}
		dst, err = local()
	default: // Remote
		// The two listings are independent, so neither waits for the other.
		var srcErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			src, srcErr = mdl.ListRemoteEntries(ctx, spec.SrcPrefix, spec.SrcBucket)
		}()
		dst, err = spec.dstModel(mdl).ListRemoteEntries(ctx, spec.DstPrefix, spec.DstBucket)
		wg.Wait()
		if srcErr != nil {
			err = srcErr
		}
	}
	if err != nil {
		return nil, nil, err
	}

	// Exclusions are applied before anything else looks at the entries, so
	// neither the diff nor a delete-extraneous pass can see a filtered path.
	src = ApplyExcludes(src, spec.Exclude)
	dst = ApplyExcludes(dst, spec.Exclude)
	src = DropUnder(src, opaque)
	dst = DropUnder(dst, opaque)
	// The trash is invisible to sync on BOTH sides of a local↔remote run. The
	// local side is filtered by the paths it mirrors remotely: dropping the
	// trash from the remote side alone made a local copy of it (a download
	// of the bucket root) an upload into the trash, or a delete-extraneous
	// victim of a download sync.
	switch spec.Dir {
	case Upload, Both:
		src = DropTrash(src, spec.DstPrefix, spec.Trash)
		dst = DropTrash(dst, spec.DstPrefix, spec.Trash)
	case Download:
		src = DropTrash(src, spec.SrcPrefix, spec.Trash)
		dst = DropTrash(dst, spec.SrcPrefix, spec.Trash)
	default:
		src = DropTrash(src, spec.SrcPrefix, spec.Trash)
		dst = DropTrash(dst, spec.DstPrefix, spec.Trash)
	}

	if spec.Checksum {
		fillSums(ctx, mdl, spec, src, dst)
		// fillSums stops early on a cancel and keeps what it had; a plan
		// built from half the sums is not the scan the user waited for.
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
	}
	return src, dst, nil
}

// ParseExcludes splits the form's comma-separated pattern list. Patterns keep
// match.go's syntax, so "node_modules" is a substring, "*.tmp" a glob and
// "re:^build/" a regex — the same three dialects the filter and the search
// use, learned once.
func ParseExcludes(text string) []string {
	var out []string
	for _, p := range strings.Split(text, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Excluded reports whether a relative path matches any pattern. A path is also
// matched by a pattern naming one of its parent directories, so "node_modules"
// excludes everything under it — the behaviour anyone typing that expects,
// and the reason the test for it is explicit.
func Excluded(rel string, patterns []match.Matcher) bool {
	if len(patterns) == 0 {
		return false
	}
	segments := strings.Split(rel, "/")
	for _, m := range patterns {
		if m.Match(rel) {
			return true
		}
		for i, seg := range segments {
			if m.Match(seg) {
				return true
			}
			// Also try each directory prefix, so "re:^build/$" works. The
			// top-level directory counts too ("build/" itself — skipping
			// it left a delete-extraneous plan free to remove the very tree
			// the pattern names); the last segment is the file, not a
			// directory, and is not tried with a slash.
			if i < len(segments)-1 && m.Match(strings.Join(segments[:i+1], "/")+"/") {
				return true
			}
		}
	}
	return false
}

// ApplyExcludes filters one side of the diff. Filtering *before* the diff is
// what makes the exclusions safe: an Excluded path is invisible to the
// planner, so a delete-extraneous run cannot decide it is extraneous.
func ApplyExcludes(entries []model.SyncEntry, patterns []string) []model.SyncEntry {
	if len(patterns) == 0 {
		return entries
	}
	ms := make([]match.Matcher, 0, len(patterns))
	for _, p := range patterns {
		ms = append(ms, match.Must(p))
	}
	out := make([]model.SyncEntry, 0, len(entries))
	for _, e := range entries {
		if Excluded(e.Rel, ms) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// DropUnder removes the entries at or below any of the given relative paths.
// It is how an unfollowed local symlink keeps its remote counterpart out of
// the diff: without it, a delete-extraneous upload sync read a symlinked
// directory as empty and planned deleting every remote copy of its files,
// and a download sync wrote straight through the link.
func DropUnder(entries []model.SyncEntry, paths []string) []model.SyncEntry {
	if len(paths) == 0 {
		return entries
	}
	out := entries[:0:0]
	for _, e := range entries {
		hidden := false
		for _, p := range paths {
			if e.Rel == p || strings.HasPrefix(e.Rel, p+"/") {
				hidden = true
				break
			}
		}
		if !hidden {
			out = append(out, e)
		}
	}
	return out
}

// WithoutMtimes returns entries with their timestamps cleared, which makes
// Plan compare by name and size alone.
func WithoutMtimes(entries []model.SyncEntry) []model.SyncEntry {
	out := make([]model.SyncEntry, len(entries))
	for i, e := range entries {
		e.Mod = time.Time{}
		out[i] = e
	}
	return out
}

// DropTrash removes the remote entries that live under the trash prefix.
// prefix is the side's sync prefix: entries are relative to it, the trash
// prefix to the bucket root.
//
// A side whose prefix is itself inside the trash is the user syncing the trash
// on purpose (a stamp folder down to disk, say), so nothing is dropped: every
// entry there starts with the trash prefix, and filtering them made that side
// look empty — "already in sync" for a source, and, with delete-extraneous,
// a plan deleting everything at the destination.
func DropTrash(entries []model.SyncEntry, prefix, trash string) []model.SyncEntry {
	if trash == "" || strings.HasPrefix(prefix, trash) {
		return entries
	}
	out := entries[:0:0]
	for _, e := range entries {
		if strings.HasPrefix(prefix+e.Rel, trash) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// CommonRels returns the paths present on both sides with the same size —
// the only ones a checksum comparison can say anything about. A path missing
// at the destination is already a create, and one whose sizes differ is
// already an update: hashing either would cost a request (and, locally, a
// full read) for no decision.
func CommonRels(src, dst []model.SyncEntry) []string {
	size := make(map[string]int64, len(dst))
	for _, e := range dst {
		size[e.Rel] = e.Size
	}
	var out []string
	for _, e := range src {
		if n, ok := size[e.Rel]; ok && n == e.Size {
			out = append(out, e.Rel)
		}
	}
	sort.Strings(out)
	return out
}

// fillSums finds out, for the paths present on both sides with one size,
// whether the contents are the same, and writes comparable sums into the entry
// slices in place.
//
// The listing already carried every object's ETag, and that is the MD5 of its
// content or, for one uploaded in parts, can be made from the content. Where it settles the question —
// the two sides have the same one, or the local file hashes to it — nothing
// more is asked, which for a tree that is mostly in sync is nearly all of it.
// An ETag that differs proves nothing (encryption and part sizes change it
// too), so only those paths cost a HEAD each: see headSums.
func fillSums(ctx context.Context, mdl *model.Model, spec Spec, src, dst []model.SyncEntry) {
	rels := CommonRels(src, dst)
	if len(rels) == 0 {
		return
	}
	srcSums, dstSums := map[string]string{}, map[string]string{}
	md5s := map[string]string{}
	var open []string
	switch spec.Dir {
	case Upload, Both, Download:
		remote := dst
		if spec.Dir == Download {
			remote = src
		}
		open = matchLocalETags(ctx, spec.LocalDir, rels, EntryMap(remote), srcSums, md5s)
		for rel, v := range srcSums {
			dstSums[rel] = v
		}
	default: // Remote
		srcE, dstE := EntryMap(src), EntryMap(dst)
		for _, rel := range rels {
			tag := srcE[rel].ETag
			if contentETag(tag) && tag == dstE[rel].ETag {
				srcSums[rel], dstSums[rel] = "ETAG:"+tag, "ETAG:"+tag
				continue
			}
			open = append(open, rel)
		}
	}
	if len(open) > 0 && ctx.Err() == nil {
		headSums(ctx, mdl, spec, open, md5s, srcSums, dstSums)
	}

	for i := range src {
		if v, ok := srcSums[src[i].Rel]; ok {
			src[i].Sum = v
		}
	}
	for i := range dst {
		if v, ok := dstSums[dst[i].Rel]; ok {
			dst[i].Sum = v
		}
	}
}

// contentETagRe is the shape of an ETag made from the content: an MD5, or the
// MD5 of the parts' MD5s and their count. Some S3 look-alikes make theirs from
// the time and the size, which two different objects can share.
var contentETagRe = regexp.MustCompile(`^[0-9a-f]{32}(-[0-9]+)?$`)

func contentETag(tag string) bool { return contentETagRe.MatchString(tag) }

// etagMisses is how many files in a row may fail to match, with none that did,
// before matchLocalETags stops reading files for it: under SSE-KMS no ETag is
// an MD5, and every file would be read here only to be read again.
const etagMisses = 16

// matchLocalETags hashes the local files whose remote ETag can be made from
// their content. For a multipart one this is more than a saving: unless the
// object also stores a whole-object checksum, nothing a request can return
// says that the contents are the same. The
// ones that match get their sum; the rest are returned. Every MD5 computed is
// left in md5s, so that headSums need not read the file again for it.
func matchLocalETags(ctx context.Context, dir string, rels []string, remote map[string]model.SyncEntry, sums, md5s map[string]string) (open []string) {
	misses := 0
	for _, rel := range rels {
		tag := remote[rel].ETag
		if !contentETag(tag) || (len(sums) == 0 && misses >= etagMisses) || ctx.Err() != nil {
			open = append(open, rel)
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if strings.Contains(tag, "-") {
			if same, _ := model.MatchesMultipartETag(ctx, path, tag, remote[rel].Size); same {
				sums[rel] = "ETAG:" + tag
			} else {
				misses++
				open = append(open, rel)
			}
			continue
		}
		v, err := model.LocalChecksum(path, "MD5")
		if err != nil {
			open = append(open, rel)
			continue
		}
		md5s[rel] = v
		if v != tag {
			misses++
			open = append(open, rel)
			continue
		}
		sums[rel] = "MD5:" + v
	}
	return open
}

// headSums resolves the checksums the listings could not.
//
// Remote sums come from the object's stored checksum (or its ETag when the
// object is single-part); local ones are computed with whatever algorithm the
// remote side reported, because two sums are only comparable when the
// algorithms match. Anything that cannot be resolved is simply left out and
// falls back to the size+mtime rule for that one path.
func headSums(ctx context.Context, mdl *model.Model, spec Spec, rels []string, md5s, srcSums, dstSums map[string]string) {
	remote := func(m *model.Model, bucket *model.Object, prefix string, out map[string]string) {
		keys := make([]string, 0, len(rels))
		for _, rel := range rels {
			keys = append(keys, prefix+rel)
		}
		sums, _ := m.RemoteChecksums(ctx, bucket, keys)
		for _, rel := range rels {
			if v, ok := sums[prefix+rel]; ok {
				out[rel] = v
			}
		}
	}

	localFor := func(want, out map[string]string) {
		for _, rel := range rels {
			algo, _ := model.SumAlgo(want[rel])
			if algo == "" {
				continue // nothing comparable on the other side
			}
			if ctx.Err() != nil {
				return
			}
			if v, ok := md5s[rel]; ok && algo == "MD5" {
				out[rel] = "MD5:" + v
				continue
			}
			v, err := model.LocalChecksum(filepath.Join(spec.LocalDir, filepath.FromSlash(rel)), algo)
			if err != nil {
				continue
			}
			out[rel] = algo + ":" + v
		}
	}

	switch spec.Dir {
	case Upload, Both:
		remote(mdl, spec.DstBucket, spec.DstPrefix, dstSums)
		localFor(dstSums, srcSums)
	case Download:
		remote(mdl, spec.SrcBucket, spec.SrcPrefix, srcSums)
		localFor(srcSums, dstSums)
	default: // Remote
		remote(mdl, spec.SrcBucket, spec.SrcPrefix, srcSums)
		remote(spec.dstModel(mdl), spec.DstBucket, spec.DstPrefix, dstSums)
	}
}

// Units projects a plan onto what the runner needs: a label, a size, and
// whether the entry removes something (deletes run only after every write).
func Units(plan []Op) []ops.SyncUnit {
	out := make([]ops.SyncUnit, 0, len(plan))
	for _, op := range plan {
		out = append(out, ops.SyncUnit{
			Label:  fmt.Sprintf("%s %s", op.Kind, op.Rel),
			Bytes:  op.Bytes,
			Delete: op.Kind == Delete,
		})
	}
	return out
}

// ApplyOp performs one planned operation. Which side is written follows
// from the direction: an upload writes to (and deletes from) S3, a download
// writes to the local tree, and a remote→remote run copies server-side between
// the two prefixes.
func ApplyOp(ctx context.Context, mdl *model.Model, spec Spec, op Op, onProgress func(written int64)) error {
	switch spec.Dir {
	case Upload:
		key := spec.DstPrefix + op.Rel
		if op.Kind == Delete {
			return mdl.DeleteKey(ctx, key, spec.DstBucket)
		}
		localPath := filepath.Join(spec.LocalDir, filepath.FromSlash(op.Rel))
		return mdl.UploadFile(ctx, localPath, key, spec.DstBucket, func(written, _ int64) {
			onProgress(written)
		})

	case Download:
		localPath := filepath.Join(spec.LocalDir, filepath.FromSlash(op.Rel))
		if op.Kind == Delete {
			return os.Remove(localPath)
		}
		// No MkdirAll here: DownloadTarget creates the parent directories
		// itself, after SafeLocalPath has checked the key stays inside
		// localDir. Doing it first created directories outside localDir for
		// a hostile "../" key before the write was refused.
		//
		// The plan already said this file must be replaced. overwrite=true
		// lets the model swap it atomically once the download succeeded —
		// pre-removing it here used to destroy the local copy even when the
		// transfer then failed or was canceled.
		_, err := mdl.DownloadTarget(ctx, model.DownloadTarget{Key: spec.SrcPrefix + op.Rel, Size: op.Bytes, ETag: op.ETag},
			spec.SrcPrefix, spec.LocalDir, spec.SrcBucket.Key, true, func(written, _ int64, _ string) {
				onProgress(written)
			})
		return err

	default: // Remote
		dstKey := spec.DstPrefix + op.Rel
		if op.Kind == Delete {
			return mdl.DeleteKey(ctx, dstKey, spec.DstBucket)
		}
		// A server-side copy moves no bytes through this process, so there is no
		// progress within an object: the gauge advances by its size once the
		// copy is acknowledged. The plan carries the source's size, so the copy
		// needs no HEAD to decide between the single-request and multipart paths.
		return mdl.CopyObjectSized(ctx, spec.SrcBucket, spec.DstBucket, spec.SrcPrefix+op.Rel, dstKey, op.Bytes)
	}
}

// ComparePlanText renders a pane comparison. It reuses the sync planner but
// re-words the three kinds: a comparison has no notion of "create" or "delete",
// only of what each side holds.
func ComparePlanText(leftLabel, rightLabel string, ops []Op, maxRows int) string {
	st := Summarize(ops)

	var b strings.Builder
	fmt.Fprintf(&b, "Compare\n  left:  %s\n  right: %s\n\n", leftLabel, rightLabel)

	if len(ops) == 0 {
		b.WriteString("Identical — same names and sizes on both sides.")
		return b.String()
	}

	fmt.Fprintf(&b, "%d only on the left, %d differing, %d only on the right\n\n",
		st.Creates, st.Updates, st.Deletes)

	for i, op := range ops {
		if i == maxRows {
			fmt.Fprintf(&b, "  ...and %d more\n", len(ops)-maxRows)
			break
		}
		line := fmt.Sprintf("  %-11s %s", CompareLabel(op.Kind), op.Rel)
		if op.Reason != "" {
			line += fmt.Sprintf("  (%s)", op.Reason)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\nComparison is by name and size only; contents are not read.")
	return b.String()
}

// CompareLabel maps a plan op kind to comparison wording.
func CompareLabel(k OpKind) string {
	switch k {
	case Update:
		return "differs"
	case Delete:
		return "right-only"
	default:
		return "left-only"
	}
}
