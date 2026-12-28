package ops

import (
	"context"
	"errors"
	"strings"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// Transfer is one object, or one folder, moved from one place to another.
type Transfer struct {
	SrcBucket, DstBucket *model.Object
	SrcKey, DstKey       string
	IsFolder             bool
	// Keys, for a folder that has been moved, are the destination keys the
	// move wrote. They are what makes it reversible: the destination may have
	// held objects before, and may hold new ones now, and an undo that moved
	// the folder back wholesale took those along.
	Keys []string
	// Size is a file's size when SizeKnown is set; it spares the copy a HEAD.
	Size      int64
	SizeKnown bool
}

// Inverse is the transfer that puts t back, moving only what t wrote.
func (t Transfer) Inverse() Transfer {
	inv := t
	inv.SrcBucket, inv.DstBucket = t.DstBucket, t.SrcBucket
	inv.SrcKey, inv.DstKey = t.DstKey, t.SrcKey
	inv.Keys = nil
	if t.IsFolder {
		src, dst := model.NormalizePrefix(t.SrcKey), model.NormalizePrefix(t.DstKey)
		inv.Keys = make([]string, len(t.Keys))
		for i, k := range t.Keys {
			inv.Keys[i] = src + strings.TrimPrefix(k, dst)
		}
	}
	return inv
}

// Remaining is what of todo is left once moved has happened: whole transfers,
// and the untouched part of a folder that moved only partly.
func Remaining(todo, moved []Transfer) []Transfer {
	type id struct{ srcB, src, dstB, dst string }
	idOf := func(t Transfer) id {
		return id{bucketLabel(t.SrcBucket), t.SrcKey, bucketLabel(t.DstBucket), t.DstKey}
	}
	done := map[id]map[string]bool{}
	for _, t := range moved {
		keys := done[idOf(t)]
		if keys == nil {
			keys = map[string]bool{}
			done[idOf(t)] = keys
		}
		for _, k := range t.Keys {
			keys[k] = true
		}
	}
	var rest []Transfer
	for _, t := range todo {
		keys, ok := done[idOf(t)]
		if !ok {
			rest = append(rest, t)
			continue
		}
		if !t.IsFolder {
			continue
		}
		var left []string
		for _, k := range t.Keys {
			if !keys[k] {
				left = append(left, k)
			}
		}
		if len(left) > 0 {
			t.Keys = left
			rest = append(rest, t)
		}
	}
	return rest
}

// PairMover is the port PairMove works through. It is model.Model.
type PairMover interface {
	Mover
	FilesMover
	// MoveKeysOnly moves, from under one prefix to under another, just the
	// objects whose destination key is in only.
	MoveKeysOnly(ctx context.Context, srcBucket, dstBucket *model.Object, srcKey, dstKey string,
		only map[string]bool, progress func(done, total int, key string)) (int, error)
}

// PairMove moves each of a list of objects to a place of its own: an undo, a
// batch rename, a restore from the trash. (Copy is the other shape, many
// objects into one destination.) Destinations are overwritten unless Skip
// names them; whoever builds the operation has asked about that already.
type PairMove struct {
	// Name heads the report ("Undo", "Rename"), Title the job.
	Name, Title string
	// DoneLabel is what the report calls the finished count ("Done" if empty).
	DoneLabel string
	Pairs     []Transfer
	// Skip holds destination keys to leave alone, sources included.
	Skip  map[string]bool
	Mover PairMover
	// OnMoved gets what was moved, after each run that moved anything, a
	// retry's included. A folder that failed part-way is there with the keys
	// that did move.
	OnMoved func([]Transfer)
}

func (p *PairMove) Describe() Descriptor {
	return Descriptor{
		Kind: KindMove, Name: p.Name, Title: p.Title, DoneLabel: p.DoneLabel,
		TotalItems: len(p.Pairs), ServerSide: true, RefreshAfter: true,
	}
}

func (p *PairMove) Run(ctx context.Context, rep Reporter) Result {
	led := &ledger{}
	total := len(p.Pairs)
	finished := 0
	step := func(active string) {
		rep.Progress(Progress{Items: finished, TotalItems: total, ByObject: true, Active: []string{active}})
	}
	var moved []Transfer
	failedAt := map[int]bool{}
	fail := func(i int, err error) {
		led.fail(p.Pairs[i].SrcKey, err)
		failedAt[i] = true
	}

	// Files that share a bucket pair go together: copied in parallel, their
	// sources removed in one DeleteObjects batch, instead of a HEAD, a copy
	// and a delete each. A destination named twice — two trash copies of one
	// key — is left to the loop below, which does those in order.
	handled := map[int]bool{}
	for _, idx := range p.batches() {
		if ctx.Err() != nil {
			break
		}
		files := make([]model.FileMove, 0, len(idx))
		for _, i := range idx {
			size := model.SizeUnknown
			if p.Pairs[i].SizeKnown {
				size = p.Pairs[i].Size
			}
			files = append(files, model.FileMove{Src: p.Pairs[i].SrcKey, Dst: p.Pairs[i].DstKey, Size: size})
		}
		first := p.Pairs[idx[0]]
		step(files[0].Src)
		errs := p.Mover.TransferFiles(ctx, first.SrcBucket, first.DstBucket, files, true, func(src string, _ error) {
			finished++ // serialized by TransferFiles
			step(src)
		})
		for _, i := range idx {
			handled[i] = true
			err, bad := errs[p.Pairs[i].SrcKey]
			switch {
			case !bad:
				led.ok(0, false)
				moved = append(moved, p.Pairs[i])
			case ctx.Err() != nil && errors.Is(err, ctx.Err()):
				led.cancel() // stopped by the cancel, not a failure
			default:
				fail(i, err)
			}
		}
	}

	for i, t := range p.Pairs {
		if handled[i] {
			continue
		}
		if ctx.Err() != nil {
			led.cancel()
			break
		}
		step(t.SrcKey)
		if !t.IsFolder && p.Skip[t.DstKey] {
			led.skip()
			finished++
			continue
		}
		n, keys, err := p.move(ctx, t, step)
		if n > 0 && (err == nil || t.IsFolder) {
			t.Keys = keys
			moved = append(moved, t)
		}
		finished++
		switch {
		case err != nil && ctx.Err() != nil:
			led.cancel()
		case err != nil:
			fail(i, err)
		case n == 0:
			led.skip() // everything under it was kept
		default:
			led.ok(0, false)
		}
	}

	if len(moved) > 0 && p.OnMoved != nil {
		p.OnMoved(moved)
	}
	res := led.result()
	rep.Log("%s (%s): %d ok, %d failed", strings.ToLower(p.Name), p.Title, res.Done, res.Failed())
	if len(failedAt) > 0 {
		next := *p
		next.Pairs = nil
		var failed []Transfer
		for i, t := range p.Pairs {
			if failedAt[i] {
				failed = append(failed, t)
			}
		}
		// A folder that failed part-way is retried for the rest of it only.
		next.Pairs = Remaining(failed, moved)
		for _, t := range failed {
			if t.IsFolder && t.Keys == nil {
				next.Pairs = appendMissing(next.Pairs, t)
			}
		}
		res.Retry = &next
	}
	return res
}

// appendMissing adds a folder whose full key list was never known: its retry
// lists the source again, which by then holds only what is left.
func appendMissing(list []Transfer, t Transfer) []Transfer {
	for _, have := range list {
		if have.SrcKey == t.SrcKey && have.DstKey == t.DstKey {
			return list
		}
	}
	return append(list, t)
}

// move does one transfer on its own and reports how many objects went, and
// for a folder which destination keys they are.
func (p *PairMove) move(ctx context.Context, t Transfer, step func(string)) (int, []string, error) {
	var keys []string
	progress := func(_, _ int, key string) { // serialized by the model
		keys = append(keys, key)
		step(key)
	}
	if t.IsFolder && t.Keys != nil {
		only := make(map[string]bool, len(t.Keys))
		for _, k := range t.Keys {
			only[k] = true
		}
		n, err := p.Mover.MoveKeysOnly(ctx, t.SrcBucket, t.DstBucket, t.SrcKey, t.DstKey, only, progress)
		return n, keys, err
	}
	n, err := p.Mover.MoveKeys(ctx, t.SrcBucket, t.DstBucket, t.SrcKey, t.DstKey, t.IsFolder, p.Skip, progress)
	if !t.IsFolder {
		keys = nil
	}
	return n, keys, err
}

// batches groups the plain files by bucket pair, leaving out the skipped, the
// ones sharing a destination, and any group of one. Order follows Pairs.
func (p *PairMove) batches() [][]int {
	type pair struct{ src, dst string }
	type place struct{ bucket, key string }
	dsts := map[place]int{}
	for _, t := range p.Pairs {
		if !t.IsFolder {
			dsts[place{bucketLabel(t.DstBucket), t.DstKey}]++
		}
	}
	groups := map[pair][]int{}
	var order []pair
	for i, t := range p.Pairs {
		if t.IsFolder || p.Skip[t.DstKey] || dsts[place{bucketLabel(t.DstBucket), t.DstKey}] > 1 {
			continue
		}
		k := pair{bucketLabel(t.SrcBucket), bucketLabel(t.DstBucket)}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], i)
	}
	var out [][]int
	for _, k := range order {
		if len(groups[k]) > 1 {
			out = append(out, groups[k])
		}
	}
	return out
}
