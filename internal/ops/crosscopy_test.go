package ops

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
)

// crossFake records what a cross-profile transfer did to either side.
type crossFake struct {
	mu      sync.Mutex
	log     []string
	failFor map[string]error
	onCopy  func(ctx context.Context, key string) error
}

func (f *crossFake) add(s string) { f.mu.Lock(); f.log = append(f.log, s); f.mu.Unlock() }

func (f *crossFake) CopyAcross(ctx context.Context, src, dst string, progress func(int64, int64)) error {
	if f.onCopy != nil {
		if err := f.onCopy(ctx, src); err != nil {
			return err
		}
	}
	if err := f.failFor[src]; err != nil {
		return err
	}
	progress(5, 10)
	f.add("copy " + src + ">" + dst)
	return nil
}
func (f *crossFake) RemoveSource(_ context.Context, key string) error {
	f.add("rm " + key)
	return f.failFor["rm:"+key]
}
func (f *crossFake) RemoveMarkers(_ context.Context, keys []string) error {
	f.add("markers " + strings.Join(keys, ","))
	return nil
}
func (f *crossFake) sorted() string { sort.Strings(f.log); return strings.Join(f.log, " | ") }

func crossItems(keys ...string) []CrossItem {
	var out []CrossItem
	for _, k := range keys {
		out = append(out, CrossItem{SrcKey: k, DstKey: "to/" + k, Size: 10})
	}
	return out
}

func TestCrossMoveRemovesOnlyWhatLanded(t *testing.T) {
	f := &crossFake{failFor: map[string]error{"b": errors.New("denied"), "rm:c": errors.New("locked")}}
	c := &CrossCopy{Move: true, Title: "t", Items: crossItems("a", "b", "c"), Markers: []string{"d/"}, Store: f}
	rec := &recorder{}
	res := c.Run(context.Background(), rec)
	if res.Done != 1 || res.Failed() != 2 || res.Bytes != 10 {
		t.Fatalf("%+v", res)
	}
	if got := f.sorted(); got != "copy a>to/a | copy c>to/c | rm a | rm c" {
		t.Errorf("did: %s", got)
	}
	if p, _ := rec.lastProgress(); p.TotalBytes != 30 || p.Bytes != 10 || p.Items != 3 {
		t.Errorf("last progress %+v", p)
	}
	// The retry finishes the job, folder markers included.
	f.failFor, f.log = nil, nil
	if res := res.Retry.Run(context.Background(), rec); res.Done != 2 || f.sorted() != "copy b>to/b | copy c>to/c | markers d/ | rm b | rm c" {
		t.Errorf("retry %+v did: %s", res, f.sorted())
	}
}

func TestCrossCopyLeavesTheSource(t *testing.T) {
	f := &crossFake{}
	c := &CrossCopy{Items: crossItems("a", "b"), Markers: []string{"d/"}, Store: f}
	if res := c.Run(context.Background(), &recorder{}); res.Done != 2 || f.sorted() != "copy a>to/a | copy b>to/b" {
		t.Errorf("%+v did: %s", res, f.sorted())
	}
}

func TestCrossCopyCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &crossFake{onCopy: func(ctx context.Context, key string) error {
		if key == "b" {
			cancel()
		}
		return ctx.Err()
	}}
	c := &CrossCopy{Move: true, Workers: 1, Items: crossItems("a", "b", "c", "d"), Markers: []string{"x/"}, Store: f}
	res := c.Run(ctx, &recorder{})
	if !res.Canceled || res.Failed() != 0 || res.Done != 1 || f.sorted() != "copy a>to/a | rm a" {
		t.Errorf("%+v did: %s", res, f.sorted())
	}
	// Cancelled while waiting for a transfer slot: nothing starts.
	f.log = nil
	c.Gate = blockingGate{}
	if res := c.Run(ctx, &recorder{}); !res.Canceled || len(f.log) != 0 {
		t.Errorf("%+v did: %s", res, f.sorted())
	}
}
