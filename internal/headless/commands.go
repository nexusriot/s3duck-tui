package headless

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/nexusriot/s3duck-tui/internal/cli"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ops"
	"github.com/nexusriot/s3duck-tui/internal/qrterm"
)

const timeLayout = "2006-01-02 15:04:05"

func stamp(t *time.Time) string {
	if t == nil {
		return strings.Repeat(" ", len(timeLayout))
	}
	return t.Local().Format(timeLayout)
}

// ---- ls ----

func (r *runner) ls(ctx context.Context) error {
	switch len(r.o.args) {
	case 0:
		if r.o.recursive {
			return usagef("-r needs a location")
		}
		buckets, err := r.mdl.ListBuckets(ctx)
		if err != nil {
			return err
		}
		for _, b := range buckets {
			r.emit(lsRecord{Bucket: *b.Key, Created: b.LastModified},
				"%s  %s\n", stamp(b.LastModified), *b.Key)
		}
		return nil
	case 1:
	default:
		return usagef("one location at most")
	}
	u, err := parseURI(r.o.args[0])
	if err != nil {
		return err
	}
	bucket := r.enter(u.Bucket)
	// Nothing at a path is an error, as for `aws s3 ls`: a script testing
	// for a key must be able to tell. An empty bucket root is not.
	listed := 0
	done := func(err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", u, err)
		}
		if listed == 0 && u.Key != "" {
			// An empty folder made in a browser is a marker object: it is
			// there, it just holds nothing.
			if marker, _ := r.exists(ctx, bucket, asFolder(u.Key)); !marker {
				return fmt.Errorf("nothing at %s", u)
			}
		}
		return nil
	}

	if r.o.recursive {
		return done(r.mdl.ListObjectsStream(ctx, u.Key, bucket, func(page []s3t.Object, _ int) bool {
			for _, o := range page {
				listed++
				r.emitObject(u.Bucket, o)
			}
			return true
		}))
	}

	folder := u.Key
	if folder != "" && !strings.HasSuffix(folder, "/") {
		// "s3://b/report.pdf" is the object; "s3://b/logs" is the folder.
		if meta, err := r.mdl.HeadObject(ctx, bucket, folder); err == nil {
			r.emit(lsRecord{URI: cli.FormatS3URI(u.Bucket, folder), Key: folder, Name: path.Base(folder), Type: "object",
				Size: &meta.Size, LastModified: meta.LastModified, ETag: meta.ETag, StorageClass: meta.StorageClass},
				"%s %10d %s\n", stamp(meta.LastModified), meta.Size, path.Base(folder))
			return nil
		}
		folder += "/"
	}
	err = r.mdl.ListStream(ctx, folder, bucket, func(page []*model.Object, _ int) bool {
		for _, o := range page {
			listed++
			// The name relative to the folder, from the full key: the
			// listing's own display name is trimmed for the browser.
			name := strings.TrimPrefix(aws(o.FullPath), folder)
			if o.Ot == model.Folder {
				r.emit(lsRecord{URI: cli.FormatS3URI(u.Bucket, aws(o.FullPath)), Key: aws(o.FullPath), Name: name, Type: "folder"},
					"%s %10s %s\n", strings.Repeat(" ", len(timeLayout)), "PRE", name)
				continue
			}
			var size int64
			if o.Size != nil {
				size = *o.Size
			}
			r.emit(lsRecord{URI: cli.FormatS3URI(u.Bucket, aws(o.FullPath)), Key: aws(o.FullPath), Name: name, Type: "object",
				Size: &size, LastModified: o.LastModified, ETag: aws(o.Etag), StorageClass: aws(o.StorageClass)},
				"%s %10d %s\n", stamp(o.LastModified), size, name)
		}
		return true
	})
	if errors.Is(err, model.ErrTruncatedListing) {
		r.note("warning: the server ended the listing early; it may be incomplete")
		err = nil
	}
	return done(err)
}

func aws(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ---- cat ----

func (r *runner) cat(ctx context.Context) error {
	if len(r.o.args) != 1 {
		return usagef("cat takes one s3:// URI")
	}
	u, err := parseURI(r.o.args[0])
	if err != nil {
		return err
	}
	if u.Key == "" || strings.HasSuffix(u.Key, "/") {
		return usagef("%s is a folder; cat reads one object", u)
	}
	if r.o.tail != nil || r.o.follow {
		return r.tail(ctx, r.enter(u.Bucket), u)
	}
	return r.stream(ctx, r.enter(u.Bucket), u.Key, r.env.Stdout)
}

func (r *runner) stream(ctx context.Context, bucket *model.Object, key string, w io.Writer) error {
	body, _, err := r.mdl.OpenObject(ctx, bucket, key)
	if err != nil {
		return fmt.Errorf("%s: %w", cli.FormatS3URI(*bucket.Key, key), err)
	}
	defer body.Close()
	_, err = io.Copy(w, body)
	return err
}

// ---- cp ----

func (r *runner) cp(ctx context.Context) error {
	if len(r.o.args) != 2 {
		return usagef("cp takes a source and a destination")
	}
	src, dst := r.o.args[0], r.o.args[1]
	srcS3, dstS3 := cli.IsS3URI(src), cli.IsS3URI(dst)
	switch {
	case !srcS3 && !dstS3:
		return usagef("one side must be an s3:// URI (this is not a local copy tool)")
	case !srcS3:
		u, err := parseURI(dst)
		if err != nil {
			return err
		}
		return r.upload(ctx, src, u)
	case !dstS3:
		u, err := parseURI(src)
		if err != nil {
			return err
		}
		return r.download(ctx, u, dst)
	}
	su, err := parseURI(src)
	if err != nil {
		return err
	}
	du, err := parseURI(dst)
	if err != nil {
		return err
	}
	return r.copyRemote(ctx, su, du)
}

// failures counts per-item errors so a recursive copy carries on past one
// bad file and still exits non-zero.
type failures struct {
	n     int
	first error
}

func (f *failures) add(r *runner, label string, err error) {
	r.outMu.Lock()
	defer r.outMu.Unlock()
	f.n++
	if f.first == nil {
		f.first = err
	}
	line := fmt.Sprintf("failed: %s: %s", label, explain(err))
	if r.ttyErr {
		line = escapeLines(line)
	}
	fmt.Fprintln(r.env.Stderr, line)
}

// workers is how many of n objects, bytes in total, a recursive cp moves at
// once: the profile's transfer_workers, else what the TUI would use.
func (r *runner) workers(n int, bytes int64) int {
	if w := r.prof.TransferWorkers; w > 0 {
		return min(w, 16)
	}
	return ops.TransferWidth(n, bytes)
}

// each runs fn(i) for i in [0, n) on workers goroutines. It stops handing out
// work once ctx is done and returns ctx's error then; fn reports its own
// failures.
func (r *runner) each(ctx context.Context, n, workers int, fn func(i int)) error {
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}(i)
	}
	wg.Wait()
	return ctx.Err()
}

// existing lists every key under prefix once, for -n on a recursive copy:
// one listing page per thousand keys instead of a HEAD per object.
func (r *runner) existing(ctx context.Context, bucket *model.Object, prefix string) (map[string]bool, error) {
	set := map[string]bool{}
	err := r.mdl.ListObjectsStream(ctx, prefix, bucket, func(page []s3t.Object, _ int) bool {
		for _, o := range page {
			set[aws(o.Key)] = true
		}
		return true
	})
	return set, err
}

func (f *failures) err(total int) error {
	if f.n == 0 {
		return nil
	}
	return fmt.Errorf("%d of %d failed (first: %s)", f.n, total, explain(f.first))
}

// exists reports whether a key is taken, for -n. An error other than "not
// found" is returned: skipping on a failed check could hide a real object,
// and writing on one could replace it.
func (r *runner) exists(ctx context.Context, bucket *model.Object, key string) (bool, error) {
	_, err := r.mdl.HeadObject(ctx, bucket, key)
	if err == nil {
		return true, nil
	}
	if model.IsNotFound(err) {
		return false, nil
	}
	return false, err
}

func (r *runner) upload(ctx context.Context, local string, u cli.S3URI) error {
	if err := r.refuseWrite("upload"); err != nil {
		return err
	}
	if local == "-" {
		return r.uploadStdin(ctx, u)
	}
	st, err := os.Stat(local)
	if err != nil {
		return err
	}
	bucket := r.enter(u.Bucket)

	if !st.IsDir() {
		key := u.Key
		if key == "" || strings.HasSuffix(key, "/") {
			key += filepath.Base(local)
		}
		return r.uploadOne(ctx, bucket, local, key, nil)
	}
	if !r.o.recursive {
		return usagef("%s is a directory (use -r)", local)
	}
	prefix := asFolder(u.Key)
	var files, emptyDirs []string
	var bytes int64
	err = filepath.WalkDir(local, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// An empty directory has no file to carry it, so it is kept as a
		// folder marker ("dir/"), as the TUI's upload keeps it.
		if d.IsDir() && p != local {
			if ents, rerr := os.ReadDir(p); rerr == nil && len(ents) == 0 {
				emptyDirs = append(emptyDirs, p)
			}
		}
		// Regular files only: symlinks are not followed (a loop, or a link
		// out of the tree, is never what "copy this directory" meant) — but
		// a skipped one is said, or the copy looks complete when it is not.
		switch {
		case d.Type().IsRegular():
			files = append(files, p)
			if fi, err := d.Info(); err == nil {
				bytes += fi.Size()
			}
		case d.Type()&fs.ModeSymlink != 0:
			r.note("skip: %s (a symlink; not followed)", p)
		case !d.IsDir():
			r.note("skip: %s (not a regular file)", p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	var taken map[string]bool
	if r.o.noClobber {
		if taken, err = r.existing(ctx, bucket, prefix); err != nil {
			return err
		}
	}
	var f failures
	if err := r.each(ctx, len(emptyDirs), r.workers(len(emptyDirs), 0), func(i int) {
		p := emptyDirs[i]
		rel, _ := filepath.Rel(local, p)
		key := prefix + filepath.ToSlash(rel) + "/"
		if taken[key] {
			return
		}
		if err := r.mdl.CreateFolder(&key, bucket); err != nil {
			f.add(r, p, err)
			return
		}
		r.note("folder: %s", cli.FormatS3URI(*bucket.Key, key))
	}); err != nil {
		return err
	}
	if err := r.each(ctx, len(files), r.workers(len(files), bytes), func(i int) {
		p := files[i]
		rel, _ := filepath.Rel(local, p)
		key := prefix + filepath.ToSlash(rel)
		if err := r.uploadOne(ctx, bucket, p, key, taken); err != nil && ctx.Err() == nil {
			f.add(r, p, err)
		}
	}); err != nil {
		return err
	}
	return f.err(len(files) + len(emptyDirs))
}

// uploadOne uploads local to key. taken is the destination's keys when the
// caller listed them for -n; nil means "ask S3" (a single-file copy).
func (r *runner) uploadOne(ctx context.Context, bucket *model.Object, local, key string, taken map[string]bool) error {
	uri := cli.FormatS3URI(*bucket.Key, key)
	if r.o.noClobber {
		exists := taken[key]
		if taken == nil {
			var err error
			if exists, err = r.exists(ctx, bucket, key); err != nil {
				return err
			}
		}
		if exists {
			r.note("skip: %s exists", uri)
			return nil
		}
	}
	send := r.mdl.UploadFile
	if r.o.noClobber {
		send = r.mdl.CreateFile
	}
	err := send(ctx, local, key, bucket, nil)
	if errors.Is(err, model.ErrExists) {
		r.note("skip: %s exists", uri) // written since the check
		return nil
	}
	if err != nil {
		return err
	}
	r.note("upload: %s → %s", local, uri)
	return nil
}

// uploadStdin is "cp - s3://bucket/key": the body is read from stdin, to its
// end, so a pipe of unknown length works. The key has to be spelled out —
// stdin has no name to keep.
func (r *runner) uploadStdin(ctx context.Context, u cli.S3URI) error {
	if r.o.recursive {
		return usagef("-r cannot read stdin")
	}
	if u.Key == "" || strings.HasSuffix(u.Key, "/") {
		return usagef("stdin has no name: give the full key (s3://%s/%sNAME)", u.Bucket, u.Key)
	}
	if r.env.Stdin == nil {
		return fmt.Errorf("no stdin to read")
	}
	bucket := r.enter(u.Bucket)
	uri := cli.FormatS3URI(u.Bucket, u.Key)
	if r.o.noClobber {
		taken, err := r.exists(ctx, bucket, u.Key)
		if err != nil {
			return err
		}
		if taken {
			r.note("skip: %s exists", uri)
			return nil
		}
	}
	send := r.mdl.UploadReader
	if r.o.noClobber {
		send = r.mdl.CreateReader
	}
	err := send(ctx, r.env.Stdin, u.Key, bucket)
	if errors.Is(err, model.ErrExists) {
		r.note("skip: %s exists", uri) // written since the check
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", uri, err)
	}
	r.note("upload: stdin → %s", uri)
	return nil
}

// safeRel checks that a key's tail is a relative path that stays inside the
// download directory. Keys are arbitrary: "../../.bashrc" is a legal one,
// and writing it relative to the target would leave the tree.
func safeRel(rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("empty name")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%q leaves the destination directory", rel)
		}
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == "." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%q leaves the destination directory", rel)
	}
	return clean, nil
}

func (r *runner) download(ctx context.Context, u cli.S3URI, local string) error {
	bucket := r.enter(u.Bucket)
	if !r.o.recursive {
		if u.Key == "" || strings.HasSuffix(u.Key, "/") {
			return usagef("%s is a folder (use -r)", u)
		}
		if local == "-" {
			return r.stream(ctx, bucket, u.Key, r.env.Stdout)
		}
		target := local
		if st, err := os.Stat(local); (err == nil && st.IsDir()) || strings.HasSuffix(local, string(filepath.Separator)) || strings.HasSuffix(local, "/") {
			target = filepath.Join(local, path.Base(u.Key))
		}
		return r.downloadOne(ctx, bucket, u.Key, target)
	}

	prefix := asFolder(u.Key)
	var keys, markers []string
	var bytes int64
	err := r.mdl.ListObjectsStream(ctx, prefix, bucket, func(page []s3t.Object, _ int) bool {
		for _, o := range page {
			switch k := aws(o.Key); {
			case k == "":
			case strings.HasSuffix(k, "/"):
				markers = append(markers, k)
			default:
				keys = append(keys, k)
				bytes += sizeOf(o)
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if len(keys) == 0 && len(markers) == 0 {
		return fmt.Errorf("nothing under %s", cli.FormatS3URI(u.Bucket, prefix))
	}
	var f failures
	// A folder marker becomes a directory, so an empty folder survives the
	// round trip; the prefix's own marker is the destination itself.
	for _, k := range markers {
		tail := strings.TrimSuffix(strings.TrimPrefix(k, prefix), "/")
		if tail == "" {
			continue
		}
		rel, err := safeRel(tail)
		if err != nil {
			f.add(r, k, err)
			continue
		}
		if err := os.MkdirAll(filepath.Join(local, rel), 0o755); err != nil {
			f.add(r, k, err)
		}
	}
	if err := r.each(ctx, len(keys), r.workers(len(keys), bytes), func(i int) {
		k := keys[i]
		rel, err := safeRel(strings.TrimPrefix(k, prefix))
		if err != nil {
			f.add(r, k, err)
			return
		}
		if err := r.downloadOne(ctx, bucket, k, filepath.Join(local, rel)); err != nil && ctx.Err() == nil {
			f.add(r, k, err)
		}
	}); err != nil {
		return err
	}
	return f.err(len(keys) + len(markers))
}

// downloadOne writes one object to target through a temp file in the same
// directory, renamed over the target only once it is complete: an
// interrupted run never leaves a half file under the real name.
func (r *runner) downloadOne(ctx context.Context, bucket *model.Object, key, target string) error {
	if r.o.noClobber {
		if _, err := os.Lstat(target); err == nil {
			r.note("skip: %s exists", target)
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".s3duck-*")
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if err := r.stream(ctx, bucket, key, tmp); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		return err
	}
	ok = true
	r.note("download: %s → %s", cli.FormatS3URI(*bucket.Key, key), target)
	return nil
}

func (r *runner) copyRemote(ctx context.Context, su, du cli.S3URI) error {
	if err := r.refuseWrite("copy"); err != nil {
		return err
	}
	// The copy request goes to the destination; the client is pointed at
	// its region, as the browser's server-side copy is.
	srcB := model.BucketObject(su.Bucket)
	dstB := r.enter(du.Bucket)

	// taken is the destination's keys, listed once for a recursive -n; nil
	// means ask S3 about the one key.
	var taken map[string]bool
	one := func(srcKey, dstKey string, size int64) error {
		uri := cli.FormatS3URI(du.Bucket, dstKey)
		if r.o.noClobber {
			exists := taken[dstKey]
			if taken == nil {
				var err error
				if exists, err = r.exists(ctx, dstB, dstKey); err != nil {
					return err
				}
			}
			if exists {
				r.note("skip: %s exists", uri)
				return nil
			}
		}
		if err := r.mdl.CopyObjectSized(ctx, srcB, dstB, srcKey, dstKey, size); err != nil {
			return err
		}
		r.note("copy: %s → %s", cli.FormatS3URI(su.Bucket, srcKey), uri)
		return nil
	}

	if !r.o.recursive {
		if su.Key == "" || strings.HasSuffix(su.Key, "/") {
			return usagef("%s is a folder (use -r)", su)
		}
		meta, err := r.mdl.HeadObject(ctx, srcB, su.Key)
		if err != nil {
			return fmt.Errorf("%s: %w", su, err)
		}
		dstKey := du.Key
		if dstKey == "" || strings.HasSuffix(dstKey, "/") {
			dstKey += path.Base(su.Key)
		}
		return one(su.Key, dstKey, meta.Size)
	}

	srcPrefix, dstPrefix := asFolder(su.Key), asFolder(du.Key)
	if su.Bucket == du.Bucket && dstPrefix != srcPrefix && strings.HasPrefix(dstPrefix, srcPrefix) {
		return fmt.Errorf("the destination is inside the source; the copy would chase its own tail")
	}
	type item struct {
		key  string
		size int64
	}
	var items []item
	err := r.mdl.ListObjectsStream(ctx, srcPrefix, srcB, func(page []s3t.Object, _ int) bool {
		for _, o := range page {
			if k := aws(o.Key); k != "" {
				items = append(items, item{k, sizeOf(o)})
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("nothing under %s", cli.FormatS3URI(su.Bucket, srcPrefix))
	}
	if r.o.noClobber {
		if taken, err = r.existing(ctx, dstB, dstPrefix); err != nil {
			return err
		}
	}
	var f failures
	// The server moves the bytes of a copy, so their number does not count.
	if err := r.each(ctx, len(items), r.workers(len(items), 0), func(i int) {
		it := items[i]
		if err := one(it.key, dstPrefix+strings.TrimPrefix(it.key, srcPrefix), it.size); err != nil && ctx.Err() == nil {
			f.add(r, it.key, err)
		}
	}); err != nil {
		return err
	}
	return f.err(len(items))
}

// ---- rm ----

func (r *runner) rm(ctx context.Context) error {
	if len(r.o.args) != 1 {
		return usagef("rm takes one s3:// URI")
	}
	u, err := parseURI(r.o.args[0])
	if err != nil {
		return err
	}
	if err := r.refuseWrite("delete"); err != nil {
		return err
	}
	if r.prof.Trash && !r.o.permanent {
		return fmt.Errorf("profile %q uses safe delete (trash); rm deletes for good, so it needs --permanent", r.prof.Name)
	}
	bucket := r.enter(u.Bucket)

	if !r.o.recursive {
		if u.Key == "" || strings.HasSuffix(u.Key, "/") {
			return usagef("%s is a folder (use -r)", u)
		}
		// S3 answers a delete of a missing key with success; saying so is
		// more use to a script than a silent no-op.
		if _, err := r.mdl.HeadObject(ctx, bucket, u.Key); err != nil {
			if model.IsNotFound(err) {
				return fmt.Errorf("%s: no such object", u)
			}
			return err
		}
		if err := r.mdl.DeleteKey(ctx, u.Key, bucket); err != nil {
			return err
		}
		r.note("delete: %s", u)
		return nil
	}

	prefix := asFolder(u.Key)
	if prefix == "" {
		return fmt.Errorf("refusing to empty the whole bucket %s from the command line", u.Bucket)
	}
	// One listing serves both the count and the delete: the keys it saw are
	// the ones removed, in DeleteObjects batches of a thousand.
	var keys []string
	err = r.mdl.ListObjectsStream(ctx, prefix, bucket, func(page []s3t.Object, _ int) bool {
		for _, o := range page {
			if k := aws(o.Key); k != "" {
				keys = append(keys, k)
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("nothing under %s", cli.FormatS3URI(u.Bucket, prefix))
	}
	if err := r.mdl.DeleteKeys(ctx, bucket, keys); err != nil {
		return err
	}
	r.note("delete: %d objects under %s", len(keys), cli.FormatS3URI(u.Bucket, prefix))
	return nil
}

// ---- presign ----

func (r *runner) presign(context.Context) error {
	if len(r.o.args) != 1 {
		return usagef("presign takes one s3:// URI")
	}
	u, err := parseURI(r.o.args[0])
	if err != nil {
		return err
	}
	if u.Key == "" || strings.HasSuffix(u.Key, "/") {
		return usagef("%s is a folder; a link names one object", u)
	}
	if r.o.expires > model.PresignMaxTTL {
		return usagef("--expires is at most 7d (the SigV4 limit)")
	}
	bucket := r.enter(u.Bucket)
	var link string
	if r.o.put {
		if err := r.refuseWrite("hand out upload links"); err != nil {
			return err
		}
		link, err = r.mdl.PresignPutURL(bucket, u.Key, r.o.expires)
	} else {
		link, err = r.mdl.PresignGetURL(bucket, u.Key, r.o.expires)
	}
	if err != nil {
		return err
	}
	if r.o.qr {
		g, err := qrterm.Render(link)
		if err != nil {
			return err
		}
		fmt.Fprint(r.env.Stdout, g.ANSI())
	}
	fmt.Fprintln(r.env.Stdout, link)
	return nil
}
