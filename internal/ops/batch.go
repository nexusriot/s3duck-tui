package ops

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// KindBatch is a per-object change applied to a list of keys: a storage
// class, a restore request, a metadata or tag edit.
const KindBatch Kind = "batch"

// ErrUnchanged is what a Batch's Apply returns for a key it looked at and left
// alone (already in the asked-for state): counted as skipped, not done.
var ErrUnchanged = errors.New("unchanged")

// Batch applies one change to each key, BatchWorkers at a time. The keys are resolved before
// it starts — marked folders expanded to the objects in them — so the
// confirmation can say how many objects it touches, and a retry re-runs
// exactly the keys that failed.
type Batch struct {
	// Verb names the change for the job label and the log ("storage class →
	// GLACIER", "metadata").
	Verb string
	// Confirm is the pre-flight question; empty asks nothing.
	Confirm string
	Keys    []string
	// Apply changes one key. Returning ErrUnchanged counts it as skipped.
	Apply func(ctx context.Context, key string) error
}

func (b *Batch) Describe() Descriptor {
	return Descriptor{
		Kind:         KindBatch,
		Title:        fmt.Sprintf("%s: %d object(s)", b.Verb, len(b.Keys)),
		ConfirmText:  b.Confirm,
		TotalItems:   len(b.Keys),
		RefreshAfter: true,
	}
}

// BatchWorkers is how many keys a Batch applies at once. Every change is a
// round trip or two of pure latency (a HEAD, then a copy in place, a tag
// write or a restore request) with no bulk form in the S3 API, so the
// requests cannot be fewer; one at a time, a thousand objects took several
// minutes of waiting. The requests are the same either way.
const BatchWorkers = 8

func (b *Batch) Run(ctx context.Context, rep Reporter) Result {
	led := &ledger{}
	// failed is by index, so a retry lists the keys in the order given.
	failedAt := make([]bool, len(b.Keys))
	var (
		mu       sync.Mutex
		finished int
		wg       sync.WaitGroup
	)
	sem := make(chan struct{}, BatchWorkers)
	for i, key := range b.Keys {
		if ctx.Err() != nil {
			led.cancel()
			break
		}
		sem <- struct{}{}
		if ctx.Err() != nil {
			<-sem
			led.cancel()
			break
		}
		wg.Add(1)
		go func(i int, key string) {
			defer wg.Done()
			defer func() { <-sem }()
			err := b.Apply(ctx, key)
			switch {
			case err == nil:
				led.ok(0, false)
			case errors.Is(err, ErrUnchanged):
				led.skip()
			case ctx.Err() != nil:
				led.cancel()
			default:
				led.fail(key, err)
				mu.Lock()
				failedAt[i] = true
				mu.Unlock()
			}
			// Under the lock: a Reporter need not be safe for concurrent use.
			mu.Lock()
			finished++
			rep.Progress(Progress{Items: finished, TotalItems: len(b.Keys), ByObject: true, Active: []string{key}})
			mu.Unlock()
		}(i, key)
	}
	wg.Wait()
	var failed []string
	for i, bad := range failedAt {
		if bad {
			failed = append(failed, b.Keys[i])
		}
	}

	res := led.result()
	rep.Progress(Progress{Items: res.Done + res.Skipped + res.Failed(), TotalItems: len(b.Keys), ByObject: true})
	rep.Log("%s: %d changed, %d already so, %d failed", b.Verb, res.Done, res.Skipped, res.Failed())
	if len(failed) > 0 {
		next := *b
		next.Keys = failed
		next.Confirm = "" // the user already confirmed this change
		res.Retry = &next
	}
	return res
}
