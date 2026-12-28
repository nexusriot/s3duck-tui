package ops

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

func items(keys ...string) []DeleteItem {
	var out []DeleteItem
	for _, k := range keys {
		out = append(out, DeleteItem{Name: k, Key: k, IsFolder: strings.HasSuffix(k, "/")})
	}
	return out
}

func TestDeleteBatchesFilesAndRetriesFailures(t *testing.T) {
	f := newBucketFake("a", "b", "d/1", "d/2", "z")
	f.failFor["b"] = errors.New("locked")
	var gone []string
	d := &Delete{Bucket: bucketObj("b"), Items: items("a", "d/", "b"), Deleter: f, OnDeleted: func(n string) { gone = append(gone, n) }}
	res := d.Run(context.Background(), &recorder{})
	if res.Done != 2 || res.Failed() != 1 || f.list() != "b z" {
		t.Fatalf("%+v, left %s", res, f.list())
	}
	if !reflect.DeepEqual(f.calls, []string{"delete 2", "delete d/"}) || !reflect.DeepEqual(gone, []string{"a", "d/"}) {
		t.Errorf("calls %v, gone %v", f.calls, gone)
	}
	f.failFor = nil
	if res := res.Retry.Run(context.Background(), &recorder{}); res.Done != 1 || f.list() != "z" {
		t.Errorf("retry %+v, left %s", res, f.list())
	}
}

func TestDeleteToTheTrash(t *testing.T) {
	f := newBucketFake("a", "b", "d/1", "trash/old")
	d := &Delete{Bucket: bucketObj("b"), Items: items("a", "b", "d/", "trash/old"), Deleter: f,
		TrashKey: func(k string) string {
			if strings.HasPrefix(k, "trash/") {
				return ""
			}
			return "trash/" + k
		}}
	if res := d.Run(context.Background(), &recorder{}); res.Done != 4 {
		t.Fatalf("%+v", res)
	}
	if got := f.list(); got != "trash/a trash/b trash/d/1" {
		t.Errorf("bucket: %s", got)
	}
}

func TestDeleteBucketIsEmptiedFirst(t *testing.T) {
	f := newBucketFake()
	d := &Delete{Items: []DeleteItem{{Key: "x", IsBucket: true}, {Key: "y", IsBucket: true}}, Deleter: f}
	f.failFor["empty:y"] = errors.New("denied")
	res := d.Run(context.Background(), &recorder{})
	if want := []string{"empty x", "delete-bucket x", "empty y"}; !reflect.DeepEqual(f.calls, want) || res.Failed() != 1 {
		t.Errorf("calls %v, %+v", f.calls, res)
	}
}

func TestDeleteCancelledBeforeItStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newBucketFake("a", "b")
	res := (&Delete{Bucket: bucketObj("b"), Items: items("a", "b"), Deleter: f}).Run(ctx, &recorder{})
	if !res.Canceled || res.Failed() != 0 || len(f.calls) != 0 {
		t.Errorf("%+v, calls %v", res, f.calls)
	}
}

type fakeUndeleter struct {
	failures []model.DeleteFailure
	n        int
	err      error
}

func (u fakeUndeleter) UndeleteMany(context.Context, *model.Object, []model.DeletedObject) (int, []model.DeleteFailure, error) {
	return u.n, u.failures, u.err
}

func TestUndeleteAccountsForEveryKey(t *testing.T) {
	ds := []model.DeletedObject{{Key: "a"}, {Key: "b"}, {Key: "c"}}
	u := &Undelete{Bucket: bucketObj("b"), Items: ds, Undeleter: fakeUndeleter{n: 2, failures: []model.DeleteFailure{{Key: "b", Err: errors.New("denied")}}}}
	res := u.Run(context.Background(), &recorder{})
	if res.Done != 2 || res.Failed() != 1 || res.Note != "Undeleted 2 object(s)" {
		t.Errorf("%+v", res)
	}
	if next := res.Retry.(*Undelete); len(next.Items) != 1 || next.Items[0].Key != "b" {
		t.Errorf("retry %+v", next.Items)
	}
	u.Undeleter = fakeUndeleter{err: errors.New("503")}
	if res := u.Run(context.Background(), &recorder{}); res.Failed() != 3 {
		t.Errorf("a refused request: %+v", res)
	}
}
