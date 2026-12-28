package ops

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// fakeMover stands in for the server-side copy/move.
type fakeMover struct {
	mu sync.Mutex
	// objectsFor is how many objects each source key expands to.
	objectsFor map[string]int
	failFor    map[string]error
	calls      []moverCall
	// emit drives the per-object progress callback.
	emit bool
}

type moverCall struct {
	move           bool
	srcKey, dstKey string
	isFolder       bool
	skip           map[string]bool
}

func (m *fakeMover) run(move bool, ctx context.Context, srcKey, dstKey string, isFolder bool,
	skip map[string]bool, progress func(done, total int, key string)) (int, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	m.mu.Lock()
	m.calls = append(m.calls, moverCall{move, srcKey, dstKey, isFolder, skip})
	err := m.failFor[srcKey]
	n, ok := m.objectsFor[srcKey]
	if !ok {
		n = 1
	}
	m.mu.Unlock()

	if err != nil {
		return 0, err
	}
	if m.emit && progress != nil {
		for i := 1; i <= n; i++ {
			progress(i, n, srcKey)
		}
	}
	return n, nil
}

func (m *fakeMover) CopyKeys(ctx context.Context, _, _ *model.Object, srcKey, dstKey string,
	isFolder bool, skip map[string]bool, progress func(int, int, string)) (int, error) {
	return m.run(false, ctx, srcKey, dstKey, isFolder, skip, progress)
}

func (m *fakeMover) MoveKeys(ctx context.Context, _, _ *model.Object, srcKey, dstKey string,
	isFolder bool, skip map[string]bool, progress func(int, int, string)) (int, error) {
	return m.run(true, ctx, srcKey, dstKey, isFolder, skip, progress)
}

func (m *fakeMover) dstKeys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.calls))
	for _, c := range m.calls {
		out = append(out, c.dstKey)
	}
	return out
}

func newCopy(mv *fakeMover, items ...CopyItem) *Copy {
	return &Copy{
		Title:         "Copy",
		Items:         items,
		SrcBucket:     bucketObj("src"),
		DstBucket:     bucketObj("dst"),
		DstBucketName: "dst",
		DstPrefix:     "to/",
		Mover:         mv,
	}
}

func file(name string) CopyItem { return CopyItem{ShortName: name, SrcKey: "from/" + name} }
func folder(name string) CopyItem {
	return CopyItem{ShortName: name, SrcKey: "from/" + name + "/", IsFolder: true}
}

func TestCopyHappyPath(t *testing.T) {
	mv := &fakeMover{}
	c := newCopy(mv, file("a.txt"), file("b.txt"))

	res := c.Run(context.Background(), &recorder{})

	if res.Done != 2 || res.Failed() != 0 || res.Canceled {
		t.Fatalf("result = %+v", res)
	}
	if res.Objects != 2 {
		t.Errorf("objects = %d, want 2", res.Objects)
	}
	if res.Retry != nil {
		t.Error("a clean run should offer no retry")
	}
}

// A folder's destination key must end in "/" or the server writes the whole
// tree under a key that is a file name.
func TestCopyAppendsSlashForFolders(t *testing.T) {
	mv := &fakeMover{}
	c := newCopy(mv, file("a.txt"), folder("docs"))

	c.Run(context.Background(), &recorder{})

	got := mv.dstKeys()
	want := []string{"to/a.txt", "to/docs/"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("destination keys = %v, want %v", got, want)
	}
}

// Items are the user's selection; objects are what the server wrote. A folder
// item is many objects, so reporting items alone would hide the real scale.
func TestCopyCountsObjectsSeparatelyFromItems(t *testing.T) {
	mv := &fakeMover{objectsFor: map[string]int{"from/docs/": 412}}
	c := newCopy(mv, folder("docs"), file("a.txt"))

	res := c.Run(context.Background(), &recorder{})

	if res.Done != 2 {
		t.Errorf("done = %d items, want 2", res.Done)
	}
	if res.Objects != 413 {
		t.Errorf("objects = %d, want 413", res.Objects)
	}
}

func TestCopyUsesMoveKeysWhenMoving(t *testing.T) {
	mv := &fakeMover{}
	c := newCopy(mv, file("a.txt"))
	c.Move = true

	c.Run(context.Background(), &recorder{})

	mv.mu.Lock()
	defer mv.mu.Unlock()
	if len(mv.calls) != 1 || !mv.calls[0].move {
		t.Errorf("calls = %+v, want one move", mv.calls)
	}
}

func TestCopyDescribeKind(t *testing.T) {
	if got := newCopy(&fakeMover{}, file("a")).Describe().Kind; got != KindCopy {
		t.Errorf("kind = %q, want copy", got)
	}
	m := newCopy(&fakeMover{}, file("a"))
	m.Move = true
	if got := m.Describe().Kind; got != KindMove {
		t.Errorf("kind = %q, want move", got)
	}
	// Both change the bucket, so the browser has to re-list afterwards.
	if !m.Describe().RefreshAfter {
		t.Error("a move should ask for a refresh")
	}
}

// The undo ledger is the caller's business, but it can only be built from what
// actually moved — a failed item must not appear in it.
func TestCopyReportsOnlyWhatMoved(t *testing.T) {
	mv := &fakeMover{failFor: map[string]error{"from/b.txt": errors.New("boom")}}
	c := newCopy(mv, file("a.txt"), file("b.txt"), folder("docs"))
	c.Move = true

	var moved []Transfer
	c.OnMoved = func(m []Transfer) { moved = m }

	res := c.Run(context.Background(), &recorder{})

	if res.Failed() != 1 {
		t.Fatalf("failures = %v, want 1", res.Failures)
	}
	if len(moved) != 2 {
		t.Fatalf("recorded %d moves, want 2", len(moved))
	}
	for _, m := range moved {
		if strings.Contains(m.SrcKey, "b.txt") {
			t.Errorf("a failed item was recorded as moved: %+v", m)
		}
	}
	if moved[1].DstKey != "to/docs/" || !moved[1].IsFolder {
		t.Errorf("folder move recorded as %+v", moved[1])
	}
}

func TestCopyDoesNotRecordMovesForACopy(t *testing.T) {
	called := false
	c := newCopy(&fakeMover{}, file("a.txt"))
	c.OnMoved = func([]Transfer) { called = true }

	c.Run(context.Background(), &recorder{})

	if called {
		t.Error("a copy recorded an undo entry; nothing was moved")
	}
}

// Nothing moved means nothing to undo: a fully failed move must not leave an
// undo entry pointing at a destination that was never written.
func TestCopyNoUndoWhenEverythingFailed(t *testing.T) {
	mv := &fakeMover{failFor: map[string]error{"from/a.txt": errors.New("boom")}}
	c := newCopy(mv, file("a.txt"))
	c.Move = true
	called := false
	c.OnMoved = func([]Transfer) { called = true }

	res := c.Run(context.Background(), &recorder{})

	if called {
		t.Error("an undo entry was recorded for a move that wrote nothing")
	}
	if res.Done != 0 || res.Failed() != 1 {
		t.Errorf("result = %+v", res)
	}
}

func TestCopyCancelStopsDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mv := &fakeMover{}
	c := newCopy(mv, file("a"), file("b"), file("c"))

	res := c.Run(ctx, &recorder{})

	if !res.Canceled {
		t.Error("result should be marked cancelled")
	}
	mv.mu.Lock()
	defer mv.mu.Unlock()
	if len(mv.calls) != 0 {
		t.Errorf("made %d calls with a dead context", len(mv.calls))
	}
}

// The skip set is decided by the overwrite scan before the run; the server is
// never asked about those keys, so the report states the scan's decision.
func TestCopyReportsTheSkipSet(t *testing.T) {
	mv := &fakeMover{}
	c := newCopy(mv, file("a.txt"))
	c.Skip = map[string]bool{"to/x": true, "to/y": true}

	res := c.Run(context.Background(), &recorder{})

	if res.Skipped != 2 {
		t.Errorf("skipped = %d, want 2", res.Skipped)
	}
	mv.mu.Lock()
	defer mv.mu.Unlock()
	if len(mv.calls[0].skip) != 2 {
		t.Errorf("the skip set did not reach the mover: %v", mv.calls[0].skip)
	}
}

func TestCopyRetryCoversOnlyTheFailures(t *testing.T) {
	mv := &fakeMover{failFor: map[string]error{"from/b.txt": errors.New("boom")}}
	c := newCopy(mv, file("a.txt"), file("b.txt"), file("c.txt"))

	res := c.Run(context.Background(), &recorder{})

	rc, ok := res.Retry.(*Copy)
	if !ok {
		t.Fatalf("retry is %T, want *Copy", res.Retry)
	}
	if len(rc.Items) != 1 || rc.Items[0].ShortName != "b.txt" {
		t.Errorf("retry items = %v, want just b.txt", rc.Items)
	}
	if rc.DstPrefix != c.DstPrefix || rc.Move != c.Move {
		t.Error("the retry changed where the items go or how")
	}
}

// Progress for a server-side operation is measured in objects: no bytes pass
// through this process, so a byte rate would be a fiction.
func TestCopyReportsObjectProgress(t *testing.T) {
	mv := &fakeMover{emit: true, objectsFor: map[string]int{"from/docs/": 3}}
	c := newCopy(mv, folder("docs"))
	rep := &recorder{}

	c.Run(context.Background(), rep)

	last, ok := rep.lastProgress()
	if !ok {
		t.Fatal("no progress reported")
	}
	if !last.ByObject {
		t.Error("progress should be flagged as object-counted")
	}
	if last.Items != 3 || last.TotalItems != 3 {
		t.Errorf("progress = %d/%d, want 3/3", last.Items, last.TotalItems)
	}
	if last.Bytes != 0 || last.TotalBytes != 0 {
		t.Errorf("a server-side copy claimed byte progress: %+v", last)
	}
}

// TestCopyRetryDoesNotReplayTheMoveCallback pins the one-shot bookkeeping that
// hangs off a move.
//
// OnMoved is not just an undo ledger: the controller also uses it to consume
// the cut clipboard and to clear the marks in the source scope. Those belong to
// the run that moved the items. A retry carrying the same callback applies them
// a second time, to whatever state exists by then — so a user who retried a
// partly-failed paste after yanking something else had that new clipboard
// silently wiped, and marks they had re-made in the source folder cleared.
func TestCopyRetryDoesNotReplayTheMoveCallback(t *testing.T) {
	mv := &fakeMover{failFor: map[string]error{"from/b.txt": errors.New("boom")}}
	c := newCopy(mv, file("a.txt"), file("b.txt"))
	c.Move = true

	runs := 0
	c.OnMoved = func([]Transfer) { runs++ }

	res := c.Run(context.Background(), &recorder{})
	if runs != 1 {
		t.Fatalf("OnMoved ran %d times on the first pass, want 1", runs)
	}

	rc, ok := res.Retry.(*Copy)
	if !ok {
		t.Fatalf("retry is %T, want *Copy", res.Retry)
	}
	if rc.OnMoved != nil {
		t.Error("the retry carries the original run's move callback; running it would redo that run's clipboard and mark bookkeeping")
	}

	// Let the retry succeed, so the callback would fire if it were still there.
	mv.failFor = nil
	rc.Run(context.Background(), &recorder{})

	if runs != 1 {
		t.Errorf("OnMoved ran %d times in total, want 1: the retry replayed the original run's bookkeeping", runs)
	}
}

// A move whose destination the user kept never happened, so it must not be
// recorded for undo — an undo "moving it back" copied the kept destination over
// the untouched source and then deleted it — nor counted as done as well as
// skipped.
func TestCopySkippedFileIsNeitherDoneNorMoved(t *testing.T) {
	mv := &fakeMover{}
	c := newCopy(mv, file("a.txt"), file("b.txt"))
	c.Move = true
	c.Skip = map[string]bool{"to/a.txt": true}

	var moved []Transfer
	c.OnMoved = func(m []Transfer) { moved = m }

	res := c.Run(context.Background(), &recorder{})

	if res.Done != 1 || res.Skipped != 1 {
		t.Errorf("done = %d, skipped = %d; want 1 and 1", res.Done, res.Skipped)
	}
	if len(moved) != 1 || moved[0].SrcKey != "from/b.txt" {
		t.Fatalf("moved = %+v, want only from/b.txt", moved)
	}
}

// A folder move records the keys it wrote, so that its undo leaves alone what
// the user kept and whatever else is in the destination.
func TestCopyFolderMoveRecordsWhatItWrote(t *testing.T) {
	mv := newBucketFake("from/docs/a", "from/docs/kept", "to/docs/kept", "to/docs/older")
	c := newCopy(&fakeMover{}, folder("docs"))
	c.Mover = mv
	c.Move = true
	c.Skip = map[string]bool{"to/docs/kept": true}

	var moved []Transfer
	c.OnMoved = func(m []Transfer) { moved = m }
	c.Run(context.Background(), &recorder{})

	if len(moved) != 1 || !reflect.DeepEqual(moved[0].Keys, []string{"to/docs/a"}) {
		t.Fatalf("moved = %+v, want the folder with the one key it wrote", moved)
	}
	undo := &PairMove{Name: "Undo", Pairs: []Transfer{moved[0].Inverse()}, Mover: mv}
	if res := undo.Run(context.Background(), &recorder{}); res.Done != 1 || res.Failed() != 0 {
		t.Errorf("undo: %+v", res)
	}
	want := "from/docs/a from/docs/kept to/docs/kept to/docs/older"
	if got := mv.list(); got != want {
		t.Errorf("after the undo: %s\nwant %s", got, want)
	}
}

// A cancel is not a failure: reporting the in-flight item as failed offered a
// retry covering it alone and silently dropped every item never dispatched.
func TestCopyCancelMidRunIsNotAFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	mv := &fakeMover{}
	c := newCopy(mv, file("a"), file("b"), file("c"))
	c.Mover = cancelOnCall{inner: mv, cancel: cancel, at: "from/a"}

	res := c.Run(ctx, &recorder{})

	if !res.Canceled || res.Failed() != 0 || res.Retry != nil {
		t.Errorf("result = %+v; want canceled with no failures and no retry", res)
	}
}

// cancelOnCall cancels the run while the named source is in flight and
// reports what the model reports then: the context's error.
type cancelOnCall struct {
	inner  *fakeMover
	cancel context.CancelFunc
	at     string
}

func (m cancelOnCall) CopyKeys(ctx context.Context, a, b *model.Object, srcKey, dstKey string,
	isFolder bool, skip map[string]bool, progress func(int, int, string)) (int, error) {
	return m.MoveKeys(ctx, a, b, srcKey, dstKey, isFolder, skip, progress)
}

func (m cancelOnCall) MoveKeys(ctx context.Context, a, b *model.Object, srcKey, dstKey string,
	isFolder bool, skip map[string]bool, progress func(int, int, string)) (int, error) {
	if srcKey == m.at {
		m.cancel()
		return 0, ctx.Err()
	}
	return m.inner.MoveKeys(ctx, a, b, srcKey, dstKey, isFolder, skip, progress)
}

// filesMover is a fakeMover that also takes files in one TransferFiles call.
type filesMover struct {
	fakeMover
	batches [][]model.FileMove
	moves   []bool
}

func (m *filesMover) TransferFiles(ctx context.Context, _, _ *model.Object, files []model.FileMove,
	move bool, done func(string, error)) map[string]error {
	m.mu.Lock()
	m.batches = append(m.batches, files)
	m.moves = append(m.moves, move)
	m.mu.Unlock()
	errs := map[string]error{}
	for _, f := range files {
		err := m.failFor[f.Src]
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			errs[f.Src] = err
		}
		if done != nil {
			done(f.Src, err)
		}
	}
	return errs
}

// With a mover that can, a selection's files go out in one TransferFiles call
// — with their listed sizes, a skipped file left out — while folders still go
// one MoveKeys each; the ledger, the undo record and the retry set come out
// as the per-item path would make them.
func TestCopySendsFilesAsOneBatch(t *testing.T) {
	mv := &filesMover{fakeMover: fakeMover{failFor: map[string]error{"from/bad.txt": errors.New("denied")}}}
	sized := file("a.txt")
	sized.Size, sized.SizeKnown = 42, true
	c := newCopy(&mv.fakeMover, sized, file("b.txt"), file("bad.txt"), file("kept.txt"), folder("docs"))
	c.Mover = mv
	c.Move = true
	c.Skip = map[string]bool{"to/kept.txt": true}
	var moved []Transfer
	c.OnMoved = func(m []Transfer) { moved = m }

	res := c.Run(context.Background(), &recorder{})

	if len(mv.batches) != 1 || !mv.moves[0] {
		t.Fatalf("TransferFiles calls = %d (move %v), want one move", len(mv.batches), mv.moves)
	}
	var got []string
	for _, f := range mv.batches[0] {
		got = append(got, f.Src+">"+f.Dst)
	}
	if strings.Join(got, ",") != "from/a.txt>to/a.txt,from/b.txt>to/b.txt,from/bad.txt>to/bad.txt" {
		t.Errorf("batch = %v", got)
	}
	if b := mv.batches[0]; b[0].Size != 42 || b[1].Size != model.SizeUnknown {
		t.Errorf("sizes = %d, %d; want the listed 42 and unknown", b[0].Size, b[1].Size)
	}
	if k := mv.dstKeys(); len(k) != 1 || k[0] != "to/docs/" {
		t.Errorf("per-item calls = %v, want only the folder", k)
	}
	if res.Done != 3 || res.Failed() != 1 || res.Canceled {
		t.Errorf("result = %+v, want 3 done (2 files + folder), 1 failed", res)
	}
	if len(moved) != 3 {
		t.Errorf("moved = %d, want 3", len(moved))
	}
	for _, m := range moved {
		if m.SrcKey == "from/a.txt" && (!m.SizeKnown || m.Size != 42) {
			t.Errorf("a.txt's move record lost its size (%d, %v): the undo would HEAD it", m.Size, m.SizeKnown)
		}
	}
	if res.Retry == nil {
		t.Fatal("no retry for the failed file")
	}
	if items := res.Retry.(*Copy).Items; len(items) != 1 || items[0].ShortName != "bad.txt" {
		t.Errorf("retry items = %+v", items)
	}
}

// A single file is not worth a batch: it takes the per-item path.
func TestCopyLoneFileIsNotBatched(t *testing.T) {
	mv := &filesMover{}
	c := newCopy(&mv.fakeMover, file("a.txt"), folder("docs"))
	c.Mover = mv
	c.Run(context.Background(), &recorder{})
	if len(mv.batches) != 0 || len(mv.dstKeys()) != 2 {
		t.Errorf("batches %d, per-item %v", len(mv.batches), mv.dstKeys())
	}
}

// A cancel during the batch is a cancel, not a list of failures to retry.
func TestCopyBatchCancelIsNotFailure(t *testing.T) {
	mv := &filesMover{}
	c := newCopy(&mv.fakeMover, file("a.txt"), file("b.txt"), folder("docs"))
	c.Mover = mv
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := c.Run(ctx, &recorder{})
	if !res.Canceled || res.Failed() != 0 || res.Retry != nil {
		t.Errorf("result = %+v", res)
	}
}
