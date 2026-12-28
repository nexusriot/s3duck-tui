package ops

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// bucketFake is one bucket in memory, behind every port that moves or deletes
// objects. Values are the key an object started under, so a test can tell what
// ended up where.
type bucketFake struct {
	mu      sync.Mutex
	objs    map[string]string
	failFor map[string]error // by source key
	// calls records the request shapes: "batch N", "move KEY", …
	calls []string
	// onCopy runs before each object is copied.
	onCopy func(src string)
}

func newBucketFake(keys ...string) *bucketFake {
	f := &bucketFake{objs: map[string]string{}, failFor: map[string]error{}}
	for _, k := range keys {
		f.objs[k] = k
	}
	return f
}

func (f *bucketFake) list() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.objs))
	for k := range f.objs {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (f *bucketFake) log(format string, a ...any) {
	f.mu.Lock()
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
	f.mu.Unlock()
}

func (f *bucketFake) one(ctx context.Context, src, dst string, move bool) error {
	if f.onCopy != nil {
		f.onCopy(src)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failFor[src]; err != nil {
		return err
	}
	v, ok := f.objs[src]
	if !ok {
		return fmt.Errorf("%s: no such key", src)
	}
	f.objs[dst] = v
	if move {
		delete(f.objs, src)
	}
	return nil
}

func (f *bucketFake) keys(ctx context.Context, src, dst string, folder, move bool, skip func(string) bool, progress func(int, int, string)) (int, error) {
	pairs := [][2]string{{src, dst}}
	if folder {
		pairs = nil
		for _, k := range strings.Fields(f.list()) {
			if strings.HasPrefix(k, src) {
				pairs = append(pairs, [2]string{k, dst + strings.TrimPrefix(k, src)})
			}
		}
	}
	n := 0
	for _, p := range pairs {
		if skip(p[1]) {
			continue
		}
		if err := f.one(ctx, p[0], p[1], move); err != nil {
			return n, err
		}
		n++
		if progress != nil {
			progress(n, len(pairs), p[1])
		}
	}
	return n, nil
}

func (f *bucketFake) CopyKeys(ctx context.Context, _, _ *model.Object, src, dst string, folder bool, skip map[string]bool, progress func(int, int, string)) (int, error) {
	return f.keys(ctx, src, dst, folder, false, func(k string) bool { return skip[k] }, progress)
}

func (f *bucketFake) MoveKeys(ctx context.Context, _, _ *model.Object, src, dst string, folder bool, skip map[string]bool, progress func(int, int, string)) (int, error) {
	f.log("move %s", src)
	return f.keys(ctx, src, dst, folder, true, func(k string) bool { return skip[k] }, progress)
}

func (f *bucketFake) MoveKeysOnly(ctx context.Context, _, _ *model.Object, src, dst string, only map[string]bool, progress func(int, int, string)) (int, error) {
	f.log("move-only %s", src)
	return f.keys(ctx, src, dst, true, true, func(k string) bool { return !only[k] }, progress)
}

func (f *bucketFake) TransferFiles(ctx context.Context, _, _ *model.Object, files []model.FileMove, move bool, done func(string, error)) map[string]error {
	f.log("batch %d", len(files))
	errs := map[string]error{}
	for _, m := range files {
		err := f.one(ctx, m.Src, m.Dst, move)
		if err != nil {
			errs[m.Src] = err
		}
		if done != nil {
			done(m.Src, err)
		}
	}
	return errs
}

func (f *bucketFake) MoveFilesEach(ctx context.Context, b *model.Object, moves []model.FileMove) map[string]error {
	return f.TransferFiles(ctx, b, b, moves, true, nil)
}

func (f *bucketFake) DeleteKeysEach(ctx context.Context, _ *model.Object, keys []string) map[string]error {
	f.log("delete %d", len(keys))
	f.mu.Lock()
	defer f.mu.Unlock()
	errs := map[string]error{}
	for _, k := range keys {
		if err := f.failFor[k]; err != nil {
			errs[k] = err
			continue
		}
		delete(f.objs, k)
	}
	return errs
}

func (f *bucketFake) Delete(_ context.Context, key *string, _ *model.Object) error {
	f.log("delete %s", *key)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failFor[*key]; err != nil {
		return err
	}
	for k := range f.objs {
		if k == *key || strings.HasSuffix(*key, "/") && strings.HasPrefix(k, *key) {
			delete(f.objs, k)
		}
	}
	return nil
}

func (f *bucketFake) EmptyBucket(_ context.Context, b *model.Object) error {
	f.log("empty %s", *b.Key)
	return f.failFor["empty:"+*b.Key]
}

func (f *bucketFake) DeleteBucket(name *string) error {
	f.log("delete-bucket %s", *name)
	return nil
}

func pair(src, dst string) Transfer {
	b := bucketObj("b")
	return Transfer{SrcBucket: b, DstBucket: b, SrcKey: src, DstKey: dst, IsFolder: strings.HasSuffix(src, "/")}
}

func TestPairMoveBatchesFilesAndReportsWhatMoved(t *testing.T) {
	f := newBucketFake("a", "b", "c", "d/1", "d/2", "kept")
	f.failFor["b"] = errors.New("denied")
	var moved []Transfer
	p := &PairMove{Name: "Rename", Title: "t", Mover: f,
		Pairs:   []Transfer{pair("a", "A"), pair("b", "B"), pair("d/", "D/"), pair("kept", "K"), pair("c", "C")},
		Skip:    map[string]bool{"K": true, "D/2": true},
		OnMoved: func(m []Transfer) { moved = append(moved, m...) },
	}
	rec := &recorder{}
	res := p.Run(context.Background(), rec)
	if res.Done != 3 || res.Failed() != 1 || res.Skipped != 1 || res.Failures[0].Label != "b" {
		t.Fatalf("result %+v", res)
	}
	if got := f.list(); got != "A C D/1 b d/2 kept" {
		t.Errorf("bucket: %s", got)
	}
	if !reflect.DeepEqual(f.calls, []string{"batch 3", "move d/"}) {
		t.Errorf("calls: %v", f.calls)
	}
	if len(moved) != 3 || !reflect.DeepEqual(moved[2].Keys, []string{"D/1"}) {
		t.Errorf("moved: %+v", moved)
	}

	// The retry is the one that failed, and its result is reported as well.
	delete(f.failFor, "b")
	if res := res.Retry.Run(context.Background(), rec); res.Done != 1 || res.Retry != nil {
		t.Errorf("retry: %+v", res)
	}
	if len(moved) != 4 || moved[3].DstKey != "B" {
		t.Errorf("moved after the retry: %+v", moved)
	}
}

// Two trash copies of one key restore in order, the later one winning, rather
// than racing each other in a batch.
func TestPairMoveKeepsSharedDestinationsInOrder(t *testing.T) {
	f := newBucketFake("t1/x", "t2/x", "t1/y", "t1/z")
	p := &PairMove{Name: "Restore", Mover: f, Pairs: []Transfer{pair("t1/x", "x"), pair("t2/x", "x"), pair("t1/y", "y"), pair("t1/z", "z")}}
	if res := p.Run(context.Background(), &recorder{}); res.Done != 4 {
		t.Fatalf("%+v", res)
	}
	if f.objs["x"] != "t2/x" || !reflect.DeepEqual(f.calls, []string{"batch 2", "move t1/x", "move t2/x"}) {
		t.Errorf("x came from %s; calls %v", f.objs["x"], f.calls)
	}
}

func TestPairMoveFolderFailingPartWay(t *testing.T) {
	f := newBucketFake("d/1", "d/2", "d/3")
	f.failFor["d/2"] = errors.New("denied")
	var moved []Transfer
	p := &PairMove{Name: "Rename", Mover: f, Pairs: []Transfer{pair("d/", "e/")}, OnMoved: func(m []Transfer) { moved = append(moved, m...) }}
	res := p.Run(context.Background(), &recorder{})
	if res.Failed() != 1 || res.Retry == nil || len(moved) != 1 || !reflect.DeepEqual(moved[0].Keys, []string{"e/1"}) {
		t.Fatalf("result %+v, moved %+v", res, moved)
	}
	f.failFor = map[string]error{}
	if res := res.Retry.Run(context.Background(), &recorder{}); res.Done != 1 || f.list() != "e/1 e/2 e/3" {
		t.Errorf("retry %+v left %s", res, f.list())
	}
	// Both passes undone together put everything back.
	var back []Transfer
	for _, m := range moved {
		back = append(back, m.Inverse())
	}
	(&PairMove{Name: "Undo", Mover: f, Pairs: back}).Run(context.Background(), &recorder{})
	if f.list() != "d/1 d/2 d/3" {
		t.Errorf("after the undo: %s", f.list())
	}
}

func TestPairMoveCancelIsNotAFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newBucketFake("a", "b", "c", "d/1")
	f.onCopy = func(src string) {
		if src == "b" {
			cancel()
		}
	}
	var moved []Transfer
	p := &PairMove{Name: "Undo", Mover: f, Pairs: []Transfer{pair("a", "A"), pair("b", "B"), pair("c", "C"), pair("d/", "D/")},
		OnMoved: func(m []Transfer) { moved = m }}
	res := p.Run(ctx, &recorder{})
	if !res.Canceled || res.Failed() != 0 || res.Done != 1 || res.Retry != nil {
		t.Errorf("%+v", res)
	}
	if rest := Remaining(p.Pairs, moved); len(rest) != 3 {
		t.Errorf("remaining %+v", rest)
	}
}
