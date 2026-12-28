package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// SyncEntry is one file on either side of a sync, addressed by its path
// relative to the sync root (slash-separated on both sides so local and remote
// entries compare directly).
type SyncEntry struct {
	Rel  string
	Size int64
	Mod  time.Time
	// Sum is an optional content checksum as "ALGO:VALUE" (e.g.
	// "CRC32C:Nks/tw=="), filled only when the run asked to compare content.
	// It is what lets sync notice a file edited in place to the same size
	// with its mtime preserved — the case size+mtime provably cannot see.
	// Two sums are only comparable when their algorithms match, hence the
	// prefix.
	Sum string
	// ETag is a remote entry's ETag (quotes stripped); empty for a local
	// file. Two-way sync uses it to tell whether an object changed since the
	// last run — a new upload changes it even when size and time do not.
	ETag string
}

// SumAlgo splits an "ALGO:VALUE" sum into its parts.
func SumAlgo(sum string) (algo, value string) {
	if i := strings.Index(sum, ":"); i > 0 {
		return sum[:i], sum[i+1:]
	}
	return "", sum
}

// WalkLocal lists every regular file under root as a SyncEntry. Directories
// contribute nothing: S3 has no real directories, and empty ones would have no
// counterpart to compare against. A missing root is an error; unreadable
// entries below it abort the walk so a partial listing can never be mistaken
// for "the destination has fewer files" and trigger deletes.
//
// It is WalkLocalTree without the unfollowed links; sync, which can delete,
// must use WalkLocalTree.
func WalkLocal(root string) ([]SyncEntry, error) {
	entries, _, err := WalkLocalTree(root)
	return entries, err
}

// WalkLocalTree is WalkLocal that also reports, as slash-separated paths
// relative to root, the symbolic links below root it did not follow: links to
// directories and links that do not resolve. A link to a regular file IS
// followed, and listed with its target's size and mtime.
//
// An opaque path is not an absent one. Its contents are unknown, so the other
// side's entries under it must be left out of the comparison: treated as
// absent, a symlinked directory made a delete-extraneous upload sync plan
// deleting every remote copy of its files.
func WalkLocalTree(root string) (entries []SyncEntry, opaque []string, err error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("%s is not a directory", root)
	}

	err = walkFollowingRoot(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if fi.Mode()&os.ModeSymlink != 0 {
			st, serr := os.Stat(p)
			switch {
			case serr != nil || st.IsDir():
				opaque = append(opaque, rel)
				return nil
			case st.Mode().IsRegular():
				fi = st
			}
		}
		if fi.IsDir() || !fi.Mode().IsRegular() {
			return nil
		}
		// A partial download is not a file to mirror: an upload sync would
		// send it, a download sync would plan deleting what a resume needs.
		if IsPartialFile(fi.Name()) {
			return nil
		}
		entries = append(entries, SyncEntry{
			Rel:  rel,
			Size: fi.Size(),
			Mod:  fi.ModTime(),
		})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return entries, opaque, nil
}

// ListRemoteEntries lists the objects under prefix as SyncEntries keyed by the
// path relative to that prefix. Folder-marker keys (ending in "/") are skipped:
// they are an encoding of a directory, not a file to transfer.
func (m *Model) ListRemoteEntries(ctx context.Context, prefix string, bucket *Object) ([]SyncEntry, error) {
	prefix = NormalizePrefix(prefix)
	objs, err := m.ListObjects(ctx, prefix, bucket)
	if err != nil {
		return nil, err
	}

	out := make([]SyncEntry, 0, len(objs))
	for _, o := range objs {
		if o.Key == nil || strings.HasSuffix(*o.Key, "/") {
			continue
		}
		rel := strings.TrimPrefix(*o.Key, prefix)
		if rel == "" {
			continue
		}
		e := SyncEntry{Rel: rel, Size: aws.ToInt64(o.Size), ETag: strings.Trim(aws.ToString(o.ETag), `"`)}
		if o.LastModified != nil {
			e.Mod = *o.LastModified
		}
		out = append(out, e)
	}
	return out, nil
}

// NormalizePrefix returns a browsing path in S3 prefix form: slash-separated
// and, unless empty (the bucket root), terminated with "/".
//
// "/" is a real prefix here, not the root. S3 keys may begin with a slash, and
// the listing shows them under a folder named "/" whose path is exactly "/";
// reading that as the root sent an upload, a sync or a delete-extraneous plan
// started inside it to the whole bucket instead. A prefix the user TYPES is
// different — see NormalizeTypedPrefix.
func NormalizePrefix(key string) string {
	p := filepath.ToSlash(strings.TrimSpace(key))
	if p == "" {
		return ""
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// NormalizeTypedPrefix is NormalizePrefix for a destination prefix typed into
// a form (copy/move, sync, cross-profile copy), where a bare "/" is the user
// asking for the bucket root rather than for keys with a leading slash.
func NormalizeTypedPrefix(s string) string {
	if strings.TrimSpace(s) == "/" {
		return ""
	}
	return NormalizePrefix(s)
}

// UploadFile uploads one local file to an explicit key. Model.Upload derives
// keys from a directory walk; sync already knows the exact key each file must
// land on, so it needs this narrower entry point. progressCb reports bytes
// written for this file only.
func (m *Model) UploadFile(ctx context.Context, localPath, key string, bucket *Object, progressCb func(written, total int64)) error {
	return uploadErr(localPath, m.putFile(ctx, localPath, key, bucket, progressCb, nil))
}

// uploadErr says which file an upload failed for, in the server's own words.
func uploadErr(name string, err error) error {
	if err == nil || errors.Is(err, ErrExists) {
		return err
	}
	kept := errors.Is(err, ErrUploadKept)
	if errors.Is(err, context.Canceled) {
		if kept {
			return fmt.Errorf("upload canceled for %s: %w", name, ErrUploadKept)
		}
		return fmt.Errorf("upload canceled for %s", name)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		if kept {
			return fmt.Errorf("upload failed for %s: %s - %s; %w", name, apiErr.ErrorCode(), apiErr.ErrorMessage(), ErrUploadKept)
		}
		return fmt.Errorf("upload failed for %s: %s - %s", name, apiErr.ErrorCode(), apiErr.ErrorMessage())
	}
	return fmt.Errorf("upload failed for %s: %w", name, err)
}

func (m *Model) putFile(ctx context.Context, localPath, key string, bucket *Object, progressCb func(written, total int64), ifNoneMatch *string) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}

	stat, err := os.Stat(localPath)
	if err != nil {
		return err
	}
	fp, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer fp.Close()

	if stat.Size() >= ResumeUploadMinSize && m.Cf != nil && m.Cf.UploadState != "" {
		abs, err := filepath.Abs(localPath)
		if err != nil {
			return err
		}
		opts := m.writeOpts()
		// The type is worked out as for any upload of a file.
		var typed s3.PutObjectInput
		opts.applyPut(&typed, localPath)
		started, err := m.uploadResumable(ctx, fp, uploadState{
			Endpoint: m.Cf.Url, Profile: m.Cf.Name, Bucket: *bucket.Key, Key: key,
			LocalPath: abs, Size: stat.Size(), ModTime: stat.ModTime(),
			PartSize: uploadPartSize(stat.Size()), Write: opts,
		}, typed.ContentType, progressCb, ifNoneMatch)
		if started {
			return err
		}
	}

	client := m.transfer(ctx, *bucket.Key)
	uploader := newUploader(client, stat.Size())

	reader := &progressReader{
		r:     fp,
		total: stat.Size(),
		update: func(written, total int64) {
			if progressCb != nil {
				progressCb(written, total)
			}
		},
		limiter: m.Limiter,
		ctx:     ctx,
	}

	in := &s3.PutObjectInput{
		Bucket: aws.String(*bucket.Key),
		Key:    aws.String(key),
		Body:   reader,

		IfNoneMatch: ifNoneMatch,
	}
	m.writeOpts().applyPut(in, localPath)
	return uploadObject(ctx, client, uploader, in, stat.Size())
}

// streamPartSize is the part size for a body of unknown length: 16 MiB parts
// reach 156 GiB within S3's 10 000-part limit (the 5 MiB default stops at
// 48.8 GiB), at the cost of the uploader buffering a few parts in memory.
const streamPartSize = 16 << 20

// UploadReader uploads a body of unknown length — a pipe, stdin — to key.
// The type comes from the key's name, as for any body that is not a local
// file. It honours the throttle and the profile's write options like
// UploadFile.
func (m *Model) UploadReader(ctx context.Context, body io.Reader, key string, bucket *Object) error {
	return m.putReader(ctx, body, key, bucket, nil)
}

func (m *Model) putReader(ctx context.Context, body io.Reader, key string, bucket *Object, ifNoneMatch *string) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	client := m.transfer(ctx, *bucket.Key)
	uploader := newUploader(client, -1)
	uploader.PartSize = streamPartSize
	in := &s3.PutObjectInput{
		Bucket: aws.String(*bucket.Key),
		Key:    aws.String(key),
		Body:   &progressReader{r: body, total: -1, update: func(int64, int64) {}, limiter: m.Limiter, ctx: ctx},

		IfNoneMatch: ifNoneMatch,
	}
	m.writeOpts().applyPutForKey(in, key)
	if err := uploadObject(ctx, client, uploader, in, -1); err != nil {
		if errors.Is(err, context.Canceled) {
			return fmt.Errorf("upload canceled for %s", key)
		}
		return err
	}
	return nil
}

// DeleteKeysEach removes the given keys in DeleteObjects batches of 1000 and
// reports per key: the result holds an error for each key that was not
// deleted, and nothing for the ones that were. Like DeleteKey it refuses a
// prefix-like key rather than letting a sync delete reach a folder marker it
// did not plan. A batch whose request fails marks every key in it.
func (m *Model) DeleteKeysEach(ctx context.Context, bucket *Object, keys []string) map[string]error {
	errs := map[string]error{}
	if bucket == nil || bucket.Key == nil {
		for _, k := range keys {
			errs[k] = fmt.Errorf("bucket is nil")
		}
		return errs
	}
	var ids []s3t.ObjectIdentifier
	for _, k := range keys {
		if k == "" || strings.HasSuffix(k, "/") {
			errs[k] = fmt.Errorf("refusing to delete prefix-like key %q", k)
			continue
		}
		ids = append(ids, s3t.ObjectIdentifier{Key: aws.String(k)})
	}
	ids, single := splitXMLUnsafe(ids)
	for _, id := range single {
		if err := m.deleteOne(ctx, *bucket.Key, id); err != nil {
			errs[aws.ToString(id.Key)] = err
		}
	}
	const maxDelete = 1000
	for i := 0; i < len(ids); i += maxDelete {
		end := min(i+maxDelete, len(ids))
		batch := ids[i:end]
		out, err := m.api(ctx, *bucket.Key).DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: aws.String(*bucket.Key),
			Delete: &s3t.Delete{Objects: batch, Quiet: aws.Bool(true)},
		})
		if err != nil {
			for _, id := range batch {
				errs[aws.ToString(id.Key)] = err
			}
			continue
		}
		for _, e := range out.Errors {
			errs[aws.ToString(e.Key)] = fmt.Errorf("%s: %s", aws.ToString(e.Code), aws.ToString(e.Message))
		}
	}
	return errs
}

// DeleteKey removes a single object. Unlike Delete it never treats a trailing
// slash as a recursive prefix, so a sync delete can only ever remove the one
// file the plan named.
func (m *Model) DeleteKey(ctx context.Context, key string, bucket *Object) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	if key == "" || strings.HasSuffix(key, "/") {
		return fmt.Errorf("refusing to delete prefix-like key %q", key)
	}
	_, err := m.api(ctx, *bucket.Key).DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(*bucket.Key),
		Key:    aws.String(key),
	})
	return err
}
