package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/dustin/go-humanize"

	"github.com/nexusriot/s3duck-tui/internal/cli"
	"github.com/nexusriot/s3duck-tui/internal/match"
	"github.com/nexusriot/s3duck-tui/internal/model"
)

// ---- JSON output ----

// lsRecord is one line of `ls --json` or `find --json`. Fields that do not
// apply are left out, so a bucket line is {"bucket":…,"created":…} and a
// folder has no size.
type lsRecord struct {
	Bucket       string     `json:"bucket,omitempty"`
	Created      *time.Time `json:"created,omitempty"`
	URI          string     `json:"uri,omitempty"`
	Key          string     `json:"key,omitempty"`
	Name         string     `json:"name,omitempty"`
	Type         string     `json:"type,omitempty"`
	Size         *int64     `json:"size,omitempty"`
	LastModified *time.Time `json:"last_modified,omitempty"`
	ETag         string     `json:"etag,omitempty"`
	StorageClass string     `json:"storage_class,omitempty"`
}

// emit writes one result: rec as a JSON line with --json, otherwise the
// formatted text.
func (r *runner) emit(rec any, format string, a ...any) {
	if r.o.json {
		r.writeJSON(rec, false)
		return
	}
	fmt.Fprintf(r.env.Stdout, format, r.safeArgs(a)...)
}

// emitObject is emit for one listed object, the shape `ls -r` and find share.
func (r *runner) emitObject(bucket string, o s3t.Object) {
	key := aws(o.Key)
	size := o.Size
	r.emit(lsRecord{URI: cli.FormatS3URI(bucket, key), Key: key, Name: path.Base(key), Type: "object",
		Size: &size, LastModified: o.LastModified, ETag: strings.Trim(aws(o.ETag), `"`), StorageClass: string(o.StorageClass)},
		"%s %10d %s\n", stamp(o.LastModified), o.Size, key)
}

// writeJSON writes v as one line, or indented as a document.
func (r *runner) writeJSON(v any, indent bool) {
	var data []byte
	if indent {
		data, _ = json.MarshalIndent(v, "", "  ")
	} else {
		data, _ = json.Marshal(v)
	}
	r.env.Stdout.Write(append(data, '\n'))
}

// ---- find's predicates ----

// setPredicate records one of find's predicate flags.
func (o *opts) setPredicate(name, v string) error {
	switch name {
	case "name":
		if _, err := match.New(v); err != nil {
			return usagef("--name %q: %v", v, err)
		}
		o.name = v
	case "larger", "smaller":
		n, err := parseSize(v)
		if err != nil {
			return usagef("--%s %q: %v", name, v, err)
		}
		if name == "larger" {
			o.larger, o.hasLarger = n, true
		} else {
			o.smaller, o.hasSmaller = n, true
		}
	case "newer", "older":
		t, err := parseWhen(v, time.Now())
		if err != nil {
			return usagef("--%s %q: %v", name, v, err)
		}
		if name == "newer" {
			o.newer = t
		} else {
			o.older = t
		}
	}
	return nil
}

// parseSize reads a size: plain bytes, a one-letter binary suffix as find
// and du use it (10k, 100M, 2G, 1T — powers of 1024), or any unit
// go-humanize understands (1.5GiB, 100MB).
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
		return n, nil
	}
	mult := map[byte]float64{'k': 1 << 10, 'm': 1 << 20, 'g': 1 << 30, 't': 1 << 40}
	last := s[len(s)-1] | 0x20
	if m, ok := mult[last]; ok {
		if f, err := strconv.ParseFloat(s[:len(s)-1], 64); err == nil && f >= 0 {
			return int64(f * m), nil
		}
	}
	n, err := humanize.ParseBytes(s)
	if err != nil {
		return 0, fmt.Errorf("want bytes, or a size such as 10k, 100M, 2G or 1.5GiB")
	}
	return int64(n), nil
}

// parseWhen reads a point in time: a date, an RFC 3339 time, or an age
// before now (90m, 12h, 7d).
func parseWhen(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local); err == nil {
		return t, nil
	}
	if d, err := parseExpiry(s); err == nil {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("want a date (2025-01-31), a time (2025-01-31T12:00:00Z) or an age (90m, 12h, 7d)")
}

// findFilter is find's predicates compiled.
type findFilter struct {
	name         match.Matcher
	hasName      bool
	larger       int64
	smaller      int64
	hasLarger    bool
	hasSmaller   bool
	newer, older time.Time
	prefix       string
}

func newFindFilter(o opts, prefix string) findFilter {
	f := findFilter{larger: o.larger, smaller: o.smaller, hasLarger: o.hasLarger, hasSmaller: o.hasSmaller,
		newer: o.newer, older: o.older, prefix: prefix}
	if o.name != "" {
		f.name, f.hasName = match.Must(o.name), true
	}
	return f
}

// keep applies every predicate. --name matches the key relative to the
// searched prefix or the base name, so "*.log" finds logs at any depth and
// "2024/" finds a folder's contents.
func (f findFilter) keep(key string, size int64, mod *time.Time) bool {
	if f.hasName {
		rel := strings.TrimPrefix(key, f.prefix)
		if !f.name.Match(rel) && !f.name.Match(path.Base(key)) {
			return false
		}
	}
	if f.hasLarger && size <= f.larger {
		return false
	}
	if f.hasSmaller && size >= f.smaller {
		return false
	}
	if !f.newer.IsZero() && (mod == nil || !mod.After(f.newer)) {
		return false
	}
	if !f.older.IsZero() && (mod == nil || !mod.Before(f.older)) {
		return false
	}
	return true
}

// ---- find ----

func (r *runner) find(ctx context.Context) error {
	if len(r.o.args) != 1 {
		return usagef("find takes one s3:// location")
	}
	u, err := parseURI(r.o.args[0])
	if err != nil {
		return err
	}
	bucket := r.enter(u.Bucket)
	prefix := asFolder(u.Key)
	f := newFindFilter(r.o, prefix)
	found := 0
	err = r.mdl.ListObjectsStream(ctx, prefix, bucket, func(page []s3t.Object, _ int) bool {
		for _, o := range page {
			if f.keep(aws(o.Key), o.Size, o.LastModified) {
				found++
				r.emitObject(u.Bucket, o)
			}
		}
		return true
	})
	if err != nil {
		return fmt.Errorf("%s: %w", cli.FormatS3URI(u.Bucket, prefix), err)
	}
	r.note("%d match(es)", found)
	return nil
}

// ---- stat ----

// statRecord is `stat --json`.
type statRecord struct {
	URI                string            `json:"uri"`
	Size               int64             `json:"size"`
	ETag               string            `json:"etag"`
	LastModified       *time.Time        `json:"last_modified,omitempty"`
	ContentType        string            `json:"content_type,omitempty"`
	ContentEncoding    string            `json:"content_encoding,omitempty"`
	ContentDisposition string            `json:"content_disposition,omitempty"`
	ContentLanguage    string            `json:"content_language,omitempty"`
	CacheControl       string            `json:"cache_control,omitempty"`
	Expires            *time.Time        `json:"expires,omitempty"`
	StorageClass       string            `json:"storage_class"`
	Encryption         string            `json:"encryption,omitempty"`
	KMSKeyID           string            `json:"kms_key_id,omitempty"`
	Restore            string            `json:"restore,omitempty"`
	Redirect           string            `json:"website_redirect,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
	// TagsError says why the tags are missing: a role without
	// s3:GetObjectTagging, or a backend without tagging.
	TagsError string `json:"tags_error,omitempty"`
}

func (r *runner) stat(ctx context.Context) error {
	if len(r.o.args) != 1 {
		return usagef("stat takes one s3:// URI")
	}
	u, err := parseURI(r.o.args[0])
	if err != nil {
		return err
	}
	if u.Key == "" || strings.HasSuffix(u.Key, "/") {
		return usagef("%s is a folder; stat reads one object (du totals a folder)", u)
	}
	bucket := r.enter(u.Bucket)
	meta, err := r.mdl.HeadObject(ctx, bucket, u.Key)
	if err != nil {
		if model.IsNotFound(err) {
			return fmt.Errorf("%s: no such object", u)
		}
		return fmt.Errorf("%s: %w", u, err)
	}
	rec := statRecord{
		URI: u.String(), Size: meta.Size, ETag: meta.ETag, LastModified: meta.LastModified,
		ContentType: meta.ContentType, ContentEncoding: meta.ContentEncoding,
		ContentDisposition: meta.ContentDisposition, ContentLanguage: meta.ContentLanguage,
		CacheControl: meta.CacheControl, Expires: meta.Expires, StorageClass: meta.StorageClass,
		Encryption: meta.SSE, KMSKeyID: meta.SSEKMSKeyID, Restore: meta.Restore,
		Redirect: meta.WebsiteRedirectLocation, Metadata: meta.UserMetadata,
	}
	if rec.StorageClass == "" {
		rec.StorageClass = "STANDARD"
	}
	if tags, err := r.mdl.ObjectTags(ctx, bucket, u.Key); err == nil {
		rec.Tags = tags
	} else {
		rec.TagsError = explain(err)
	}
	if r.o.json {
		r.writeJSON(rec, true)
		return nil
	}
	w := r.env.Stdout
	line := func(label, v string) {
		if v != "" {
			fmt.Fprintf(w, "%-14s %s\n", label+":", r.outText(v))
		}
	}
	line("URI", rec.URI)
	line("Size", fmt.Sprintf("%d (%s)", rec.Size, humanize.IBytes(uint64(rec.Size))))
	line("ETag", rec.ETag)
	if rec.LastModified != nil {
		line("Modified", rec.LastModified.Local().Format(time.RFC3339))
	}
	line("Content-Type", rec.ContentType)
	line("Encoding", rec.ContentEncoding)
	line("Disposition", rec.ContentDisposition)
	line("Language", rec.ContentLanguage)
	line("Cache-Control", rec.CacheControl)
	if rec.Expires != nil {
		line("Expires", rec.Expires.Local().Format(time.RFC3339))
	}
	line("Storage class", rec.StorageClass)
	line("Encryption", strings.TrimSpace(rec.Encryption+" "+rec.KMSKeyID))
	if ongoing, expiry, ok := model.ParseRestoreStatus(rec.Restore); ok {
		if ongoing {
			line("Restore", "in progress")
		} else {
			line("Restore", "restored until "+expiry)
		}
	}
	line("Redirect", rec.Redirect)
	for _, k := range sortedKeys(rec.Metadata) {
		line("meta "+k, rec.Metadata[k])
	}
	for _, k := range sortedKeys(rec.Tags) {
		line("tag "+k, rec.Tags[k])
	}
	if rec.TagsError != "" {
		line("Tags", "unreadable ("+rec.TagsError+")")
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- du ----

// duEntry is one line of du: a folder, or the total.
type duEntry struct {
	URI     string `json:"uri"`
	Size    int64  `json:"size"`
	Objects int    `json:"objects"`
}

// duClass is the total of one storage class.
type duClass struct {
	Class   string `json:"class"`
	Size    int64  `json:"size"`
	Objects int    `json:"objects"`
}

// duReport is `du --json`.
type duReport struct {
	Total   duEntry   `json:"total"`
	Folders []duEntry `json:"folders,omitempty"`
	Classes []duClass `json:"storage_classes,omitempty"`
}

// duTally adds up a listing: the total, each folder down to depth levels
// below the prefix, and each storage class. Objects directly in a folder and
// in its subfolders both count towards it, as du counts a directory.
type duTally struct {
	prefix  string
	depth   int
	total   duEntry
	folders map[string]*duEntry
	classes map[string]*duClass
}

func newDuTally(prefix string, depth int) *duTally {
	return &duTally{prefix: prefix, depth: depth, folders: map[string]*duEntry{}, classes: map[string]*duClass{}}
}

func (t *duTally) add(key string, size int64, class string) {
	t.total.Size += size
	t.total.Objects++
	if class == "" {
		class = "STANDARD"
	}
	c := t.classes[class]
	if c == nil {
		c = &duClass{Class: class}
		t.classes[class] = c
	}
	c.Size += size
	c.Objects++

	segs := strings.Split(strings.TrimPrefix(key, t.prefix), "/")
	// The last segment is the object's own name, not a folder.
	for d := 1; d <= t.depth && d < len(segs); d++ {
		folder := strings.Join(segs[:d], "/") + "/"
		e := t.folders[folder]
		if e == nil {
			e = &duEntry{}
			t.folders[folder] = e
		}
		e.Size += size
		e.Objects++
	}
}

func (t *duTally) report(bucket string) duReport {
	rep := duReport{Total: t.total}
	rep.Total.URI = cli.FormatS3URI(bucket, t.prefix)
	names := make([]string, 0, len(t.folders))
	for n := range t.folders {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		e := *t.folders[n]
		e.URI = cli.FormatS3URI(bucket, t.prefix+n)
		rep.Folders = append(rep.Folders, e)
	}
	for _, c := range t.classes {
		rep.Classes = append(rep.Classes, *c)
	}
	sort.Slice(rep.Classes, func(i, j int) bool {
		if rep.Classes[i].Size != rep.Classes[j].Size {
			return rep.Classes[i].Size > rep.Classes[j].Size
		}
		return rep.Classes[i].Class < rep.Classes[j].Class
	})
	return rep
}

func (r *runner) du(ctx context.Context) error {
	if len(r.o.args) != 1 {
		return usagef("du takes one s3:// location")
	}
	u, err := parseURI(r.o.args[0])
	if err != nil {
		return err
	}
	bucket := r.enter(u.Bucket)
	prefix := asFolder(u.Key)
	t := newDuTally(prefix, r.o.depth)
	err = r.mdl.ListObjectsStream(ctx, prefix, bucket, func(page []s3t.Object, total int) bool {
		for _, o := range page {
			t.add(aws(o.Key), o.Size, string(o.StorageClass))
		}
		if !r.o.quiet && total > 0 && total%100000 < len(page) {
			r.note("… %d objects so far", total)
		}
		return true
	})
	if err != nil {
		return fmt.Errorf("%s: %w", cli.FormatS3URI(u.Bucket, prefix), err)
	}
	rep := t.report(u.Bucket)
	if r.o.json {
		r.writeJSON(rep, true)
		return nil
	}
	size := func(n int64) string {
		if r.o.human {
			return humanize.IBytes(uint64(n))
		}
		return strconv.FormatInt(n, 10)
	}
	for _, e := range rep.Folders {
		fmt.Fprintf(r.env.Stdout, "%12s %10d  %s\n", size(e.Size), e.Objects, r.outText(e.URI))
	}
	fmt.Fprintf(r.env.Stdout, "%12s %10d  %s  (total)\n", size(rep.Total.Size), rep.Total.Objects, r.outText(rep.Total.URI))
	if len(rep.Classes) > 1 {
		for _, c := range rep.Classes {
			fmt.Fprintf(r.env.Stdout, "%12s %10d    %s\n", size(c.Size), c.Objects, c.Class)
		}
	}
	return nil
}

// ---- mv ----

func (r *runner) mv(ctx context.Context) error {
	if len(r.o.args) != 2 {
		return usagef("mv takes a source and a destination")
	}
	src, dst := r.o.args[0], r.o.args[1]
	if !cli.IsS3URI(src) || !cli.IsS3URI(dst) {
		return usagef("mv moves between s3:// locations; for a local file, cp it and delete it yourself")
	}
	su, err := parseURI(src)
	if err != nil {
		return err
	}
	du, err := parseURI(dst)
	if err != nil {
		return err
	}
	if err := r.refuseWrite("move"); err != nil {
		return err
	}
	srcB := model.BucketObject(su.Bucket)
	dstB := r.enter(du.Bucket)

	if !r.o.recursive {
		if su.Key == "" || strings.HasSuffix(su.Key, "/") {
			return usagef("%s is a folder (use -r)", su)
		}
		if _, err := r.mdl.HeadObject(ctx, srcB, su.Key); err != nil {
			if model.IsNotFound(err) {
				return fmt.Errorf("%s: no such object", su)
			}
			return fmt.Errorf("%s: %w", su, err)
		}
		dstKey := du.Key
		if dstKey == "" || strings.HasSuffix(dstKey, "/") {
			dstKey += path.Base(su.Key)
		}
		if su.Bucket == du.Bucket && su.Key == dstKey {
			return fmt.Errorf("%s: source and destination are the same object", su)
		}
		dstURI := cli.FormatS3URI(du.Bucket, dstKey)
		if r.o.noClobber {
			taken, err := r.exists(ctx, dstB, dstKey)
			if err != nil {
				return err
			}
			if taken {
				r.note("skip: %s exists", dstURI)
				return nil
			}
		}
		if _, err := r.mdl.MoveKeys(ctx, srcB, dstB, su.Key, dstKey, false, nil, nil); err != nil {
			return fmt.Errorf("%s: %w", su, err)
		}
		r.note("move: %s → %s", su, dstURI)
		return nil
	}

	srcPrefix, dstPrefix := asFolder(su.Key), asFolder(du.Key)
	if srcPrefix == "" {
		return fmt.Errorf("refusing to move the whole bucket %s from the command line", su.Bucket)
	}
	var skip map[string]bool
	if r.o.noClobber {
		skip = map[string]bool{}
		err := r.mdl.ListObjectsStream(ctx, dstPrefix, dstB, func(page []s3t.Object, _ int) bool {
			for _, o := range page {
				skip[aws(o.Key)] = true
			}
			return true
		})
		if err != nil {
			return err
		}
	}
	n, err := r.mdl.MoveKeys(ctx, srcB, dstB, srcPrefix, dstPrefix, true, skip, func(done, total int, key string) {
		r.note("move: %s (%d of %d)", cli.FormatS3URI(du.Bucket, key), done, total)
	})
	if err != nil {
		if n > 0 {
			// What copied has moved; run the same mv again for the rest.
			return fmt.Errorf("%s: %d object(s) moved, the rest left in place: %w", cli.FormatS3URI(su.Bucket, srcPrefix), n, err)
		}
		return fmt.Errorf("%s: %w", cli.FormatS3URI(su.Bucket, srcPrefix), err)
	}
	if n == 0 && len(skip) == 0 {
		return fmt.Errorf("nothing under %s", cli.FormatS3URI(su.Bucket, srcPrefix))
	}
	r.note("moved %d object(s) to %s", n, cli.FormatS3URI(du.Bucket, dstPrefix))
	return nil
}
