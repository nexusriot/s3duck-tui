package ops

import (
	"context"
	"errors"
	"fmt"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// KindDelete removes objects, folders or buckets, or moves them to the trash.
const KindDelete Kind = "delete"

// Deleter is the port Delete works through. It is model.Model.
type Deleter interface {
	Delete(ctx context.Context, key *string, bucket *model.Object) error
	DeleteKeysEach(ctx context.Context, bucket *model.Object, keys []string) map[string]error
	EmptyBucket(ctx context.Context, bucket *model.Object) error
	DeleteBucket(name *string) error
	MoveFilesEach(ctx context.Context, bucket *model.Object, moves []model.FileMove) map[string]error
	MoveKeys(ctx context.Context, srcBucket, dstBucket *model.Object, srcKey, dstKey string,
		isFolder bool, skip map[string]bool, progress func(done, total int, key string)) (int, error)
}

// DeleteItem is one thing to delete.
type DeleteItem struct {
	// Name is the caller's own handle on it, handed back to OnDeleted.
	Name string
	// Key is a file's key, a folder's prefix or a bucket's name.
	Key                string
	IsFolder, IsBucket bool
	Size               int64
	SizeKnown          bool
}

// Delete removes the items. The confirmation comes before it, because sizing
// folders for one takes a listing.
type Delete struct {
	Bucket  *model.Object
	Items   []DeleteItem
	Deleter Deleter
	// TrashKey says where safe delete moves a key, or "" to remove it for
	// real (it is in the trash already). Nil: there is no trash.
	TrashKey func(key string) string
	// OnDeleted is called for each item that is gone.
	OnDeleted func(name string)
}

func (d *Delete) Describe() Descriptor {
	title := fmt.Sprintf("%d item(s) in %s", len(d.Items), bucketLabel(d.Bucket))
	if len(d.Items) == 1 {
		title = d.Items[0].Key
	}
	return Descriptor{Kind: KindDelete, Title: title, TotalItems: len(d.Items), ServerSide: true, RefreshAfter: true}
}

func (d *Delete) Run(ctx context.Context, rep Reporter) Result {
	led := &ledger{}
	total := len(d.Items)
	finished := 0
	failedAt := map[int]bool{}
	step := func(active string) {
		rep.Progress(Progress{Items: finished, TotalItems: total, ByObject: true, Active: []string{active}})
	}
	settle := func(i int, err error) {
		finished++
		switch {
		case err == nil:
			led.ok(0, false)
			if d.OnDeleted != nil {
				d.OnDeleted(d.Items[i].Name)
			}
		case ctx.Err() != nil && errors.Is(err, ctx.Err()):
			led.cancel()
		default:
			led.fail(d.Items[i].Key, err)
			failedAt[i] = true
		}
	}

	handled := d.deleteFiles(ctx, step, settle)
	for i, it := range d.Items {
		if handled[i] {
			continue
		}
		if ctx.Err() != nil {
			led.cancel()
			break
		}
		step(it.Key)
		settle(i, d.deleteOne(ctx, it))
	}

	res := led.result()
	verb := "delete"
	if d.TrashKey != nil {
		verb = "trash"
	}
	rep.Log("%s: %d ok, %d failed", verb, res.Done, res.Failed())
	if len(failedAt) > 0 {
		next := *d
		next.Items = nil
		for i, it := range d.Items {
			if failedAt[i] {
				next.Items = append(next.Items, it)
			}
		}
		res.Retry = &next
	}
	return res
}

// deleteFiles removes the plain files together, a thousand to a DeleteObjects
// request (after copying them side by side, when they go to the trash), and
// returns the indexes it settled. A failure is still reported per key. One
// file alone is left to the loop.
func (d *Delete) deleteFiles(ctx context.Context, step func(string), settle func(int, error)) map[int]bool {
	var idx []int
	var keys []string
	var moves []model.FileMove
	for i, it := range d.Items {
		if it.IsFolder || it.IsBucket {
			continue
		}
		idx = append(idx, i)
		if dst := d.trashFor(it.Key); dst != "" {
			size := model.SizeUnknown
			if it.SizeKnown {
				size = it.Size
			}
			moves = append(moves, model.FileMove{Src: it.Key, Dst: dst, Size: size})
			continue
		}
		keys = append(keys, it.Key)
	}
	if len(idx) < 2 || ctx.Err() != nil {
		return nil
	}
	step(fmt.Sprintf("%d files", len(idx)))
	errs := map[string]error{}
	if len(moves) > 0 {
		for k, err := range d.Deleter.MoveFilesEach(ctx, d.Bucket, moves) {
			errs[k] = err
		}
	}
	if len(keys) > 0 {
		for k, err := range d.Deleter.DeleteKeysEach(ctx, d.Bucket, keys) {
			errs[k] = err
		}
	}
	handled := map[int]bool{}
	for _, i := range idx {
		handled[i] = true
		settle(i, errs[d.Items[i].Key])
	}
	return handled
}

func (d *Delete) trashFor(key string) string {
	if d.TrashKey == nil {
		return ""
	}
	return d.TrashKey(key)
}

func (d *Delete) deleteOne(ctx context.Context, it DeleteItem) error {
	key := it.Key
	if it.IsBucket {
		// The confirmation promised the bucket's objects would go, and S3
		// only deletes empty buckets.
		if err := d.Deleter.EmptyBucket(ctx, model.BucketObject(key)); err != nil {
			return err
		}
		return d.Deleter.DeleteBucket(&key)
	}
	if dst := d.trashFor(key); dst != "" {
		_, err := d.Deleter.MoveKeys(ctx, d.Bucket, d.Bucket, key, dst, it.IsFolder, nil, nil)
		return err
	}
	return d.Deleter.Delete(ctx, &key, d.Bucket)
}

// Undeleter removes delete markers. It is model.Model.
type Undeleter interface {
	UndeleteMany(ctx context.Context, bucket *model.Object, ds []model.DeletedObject) (int, []model.DeleteFailure, error)
}

// KindUndelete brings deleted keys of a versioned bucket back.
const KindUndelete Kind = "undelete"

// Undelete removes the delete marker on top of each key.
type Undelete struct {
	Bucket    *model.Object
	Items     []model.DeletedObject
	Undeleter Undeleter
}

func (u *Undelete) Describe() Descriptor {
	return Descriptor{
		Kind:       KindUndelete,
		Title:      fmt.Sprintf("%d object(s) in %s", len(u.Items), bucketLabel(u.Bucket)),
		TotalItems: len(u.Items), ServerSide: true, RefreshAfter: true,
	}
}

func (u *Undelete) Run(ctx context.Context, rep Reporter) Result {
	led := &ledger{}
	var failed []model.DeletedObject
	for i := 0; i < len(u.Items); i += purgeChunk {
		if ctx.Err() != nil {
			led.cancel()
			break
		}
		chunk := u.Items[i:min(i+purgeChunk, len(u.Items))]
		rep.Progress(Progress{Items: i, TotalItems: len(u.Items), ByObject: true, Active: []string{chunk[0].Key}})
		n, failures, err := u.Undeleter.UndeleteMany(ctx, u.Bucket, chunk)
		for range n {
			led.ok(0, false)
		}
		bad := map[string]error{}
		for _, f := range failures {
			bad[f.Key] = f.Err
		}
		if err != nil {
			if ctx.Err() != nil {
				led.cancel()
				break
			}
			// The request itself failed, and which of the rest it reached is
			// not known. Removing a marker twice does no harm, so they are all
			// offered again.
			left := len(chunk) - n - len(failures)
			for _, d := range chunk {
				if _, named := bad[d.Key]; !named && left > 0 {
					bad[d.Key] = err
					left--
				}
			}
		}
		for _, d := range chunk {
			if e, isBad := bad[d.Key]; isBad {
				led.fail(d.Key, e)
				failed = append(failed, d)
			}
		}
	}
	res := led.result()
	if res.Done > 0 {
		res.Note = fmt.Sprintf("Undeleted %d object(s)", res.Done)
	}
	rep.Log("undelete in %s: %d restored, %d failed", bucketLabel(u.Bucket), res.Done, res.Failed())
	if len(failed) > 0 {
		next := *u
		next.Items = failed
		res.Retry = &next
	}
	return res
}
