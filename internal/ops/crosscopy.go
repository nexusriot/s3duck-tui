package ops

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// Cross-profile transfers, whose bytes pass through this process.
const (
	KindCrossCopy Kind = "xcopy"
	KindCrossMove Kind = "xmove"
)

// CrossItem is one object: where it is, and where it goes on the other side.
type CrossItem struct {
	SrcKey, DstKey string
	Size           int64
}

// CrossStore is both ends of the copy. The two may be different endpoints.
type CrossStore interface {
	// CopyAcross streams one object from the source to the destination.
	CopyAcross(ctx context.Context, srcKey, dstKey string, progress func(written, total int64)) error
	// RemoveSources deletes copied objects from the source, and returns an
	// error for each key that is still there.
	RemoveSources(ctx context.Context, keys []string) map[string]error
	// RemoveMarkers deletes the source's folder markers.
	RemoveMarkers(ctx context.Context, keys []string) error
}

// CrossCopy copies — or, with Move set, moves — objects to another profile. A
// move deletes a source object only once its copy has landed, those keys and
// nothing else, many to a request (see sourceRemover).
type CrossCopy struct {
	Move  bool
	Title string
	Items []CrossItem
	// Markers are the folder markers of moved folders. They go last, and only
	// when everything else made it.
	Markers []string
	Store   CrossStore
	// Workers is how many objects are copied at once; 0 is TransferWidth.
	Workers int
	Gate    Gate
}

func (c *CrossCopy) Describe() Descriptor {
	d := Descriptor{Kind: KindCrossCopy, Name: "Cross-profile copy", DoneLabel: "Copied", Title: c.Title, TotalItems: len(c.Items)}
	if c.Move {
		d.Kind, d.Name, d.DoneLabel, d.RefreshAfter = KindCrossMove, "Cross-profile move", "Moved", true
	}
	for _, it := range c.Items {
		d.TotalBytes += it.Size
	}
	return d
}

func (c *CrossCopy) Run(ctx context.Context, rep Reporter) Result {
	led := &ledger{}
	failedAt := make([]bool, len(c.Items))
	if !Reserve(ctx, c.Gate, rep, func() { c.copyAll(ctx, rep, led, failedAt) }) {
		led.cancel()
	}

	var failed []CrossItem
	for i, bad := range failedAt {
		if bad {
			failed = append(failed, c.Items[i])
		}
	}
	res := led.result()
	if c.Move && len(c.Markers) > 0 && !res.Canceled && len(failed) == 0 {
		if err := c.Store.RemoveMarkers(ctx, c.Markers); err != nil {
			res.Note = fmt.Sprintf("The folder markers were copied, but not removed from the source: %v", err)
		}
	}
	rep.Log("%s %s: %d ok, %d failed", c.Describe().Name, c.Title, res.Done, res.Failed())
	if len(failed) > 0 {
		next := *c
		next.Items = failed
		res.Retry = &next
	}
	return res
}

// copyAll runs the pool. Sizes come from the listing, so the totals hold even
// while several objects are part-way.
func (c *CrossCopy) copyAll(ctx context.Context, rep Reporter, led *ledger, failedAt []bool) {
	var (
		mu       sync.Mutex
		finished int
		settled  int64
		inFlight = map[int]int64{}
		wg       sync.WaitGroup
		total    = c.Describe().TotalBytes
	)
	workers := c.Workers
	if workers <= 0 {
		workers = TransferWidth(len(c.Items), total)
	}
	report := func() { // under mu
		p := Progress{Bytes: settled, TotalBytes: total, Items: finished, TotalItems: len(c.Items)}
		for i := range c.Items {
			n, on := inFlight[i]
			if !on {
				continue
			}
			p.Bytes += n
			p.Active = append(p.Active, c.Items[i].SrcKey)
			if len(p.Active) == len(inFlight) {
				break
			}
		}
		rep.Progress(p)
	}
	// drop settles moved objects whose sources have just been asked away. Not
	// under mu: it waits for the server.
	rm := &sourceRemover{}
	drop := func(batch []int) {
		if len(batch) == 0 {
			return
		}
		keys := make([]string, len(batch))
		for n, i := range batch {
			keys[n] = c.Items[i].SrcKey
		}
		// Finished even if the cancel arrives here, or the objects would be
		// left in both places.
		errs := c.Store.RemoveSources(context.WithoutCancel(ctx), keys)
		mu.Lock()
		defer mu.Unlock()
		for _, i := range batch {
			it := c.Items[i]
			if err := errs[it.SrcKey]; err != nil {
				settled -= it.Size
				led.fail(it.SrcKey, fmt.Errorf("copied, but the source was not deleted: %w", err))
				failedAt[i] = true
				continue
			}
			led.ok(it.Size, false)
		}
		report()
	}
	next := make(chan int)
	for range min(workers, len(c.Items)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				it := c.Items[i]
				mu.Lock()
				inFlight[i] = 0
				report()
				mu.Unlock()
				err := c.Store.CopyAcross(ctx, it.SrcKey, it.DstKey, func(written, _ int64) {
					mu.Lock()
					inFlight[i] = written
					report()
					mu.Unlock()
				})
				mu.Lock()
				delete(inFlight, i)
				finished++
				var batch []int
				switch {
				case err == nil:
					settled += it.Size
					if c.Move {
						batch = rm.landed(i, time.Now())
					} else {
						led.ok(it.Size, false)
					}
				case ctx.Err() != nil:
					led.cancel()
				default:
					led.fail(it.SrcKey, err)
					failedAt[i] = true
				}
				report()
				mu.Unlock()
				drop(batch)
			}
		}()
	}
dispatch:
	for i := range c.Items {
		select {
		case next <- i:
		case <-ctx.Done():
			led.cancel()
			break dispatch
		}
	}
	close(next)
	wg.Wait()
	drop(rm.pending) // a cancelled run's too: those are copied
}

// A source is removed with the others that landed around the same time: one
// request for up to sourceBatch keys instead of one each. sourceWait bounds how
// long a copied object may still be in both places, which is what an app that is
// killed leaves behind.
const (
	sourceBatch = 1000 // what DeleteObjects takes
	sourceWait  = 5 * time.Second
)

// sourceRemover collects the items whose sources can go. Not safe for
// concurrent use.
type sourceRemover struct {
	pending []int
	since   time.Time // when the oldest of them landed
}

// landed adds an item and returns a batch when one is due.
func (r *sourceRemover) landed(i int, now time.Time) []int {
	if len(r.pending) == 0 {
		r.since = now
	}
	r.pending = append(r.pending, i)
	if len(r.pending) < sourceBatch && now.Sub(r.since) < sourceWait {
		return nil
	}
	batch := r.pending
	r.pending = nil
	return batch
}

// ModelCross is the CrossStore over two clients.
type ModelCross struct {
	Src, Dst             *model.Model
	SrcBucket, DstBucket *model.Object
}

func (m ModelCross) CopyAcross(ctx context.Context, srcKey, dstKey string, progress func(written, total int64)) error {
	return model.CrossCopy(ctx, m.Src, m.SrcBucket, srcKey, m.Dst, m.DstBucket, dstKey, progress)
}

func (m ModelCross) RemoveSources(ctx context.Context, keys []string) map[string]error {
	return m.Src.DeleteKeysEach(ctx, m.SrcBucket, keys)
}

// RemoveMarkers goes through DeleteKeys: DeleteKeysEach refuses any key ending
// in "/", the guard that keeps a sync delete from reaching a prefix.
func (m ModelCross) RemoveMarkers(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	return m.Src.DeleteKeys(ctx, m.SrcBucket, keys)
}
