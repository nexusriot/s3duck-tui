package model

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Folder probes wait on the network, not on each other.
func TestFolderConflictsAreProbedSideBySide(t *testing.T) {
	var now, peak atomic.Int32
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		count := 0
		if strings.HasPrefix(r.URL.Query().Get("prefix"), "taken") {
			count = 1
		}
		fmt.Fprintf(w, `<ListBucketResult><KeyCount>%d</KeyCount></ListBucketResult>`, count)
	})
	m := fakeModel(t, f, false)
	got, err := m.Conflicts(context.Background(), BucketObject("b"), []string{"free1/", "taken2/", "free3/", "taken1/"})
	if err != nil || !reflect.DeepEqual(got, []string{"taken1/", "taken2/"}) {
		t.Errorf("got %v, %v", got, err)
	}
	if peak.Load() < 2 {
		t.Error("the folders were probed one after another")
	}
	if n := len(f.requests()); n != 4 {
		t.Errorf("%d requests, want 4", n)
	}
}

// A composite checksum in the HEAD answers verify-by-sum; asking
// GetObjectAttributes too only reports the same one.
func TestBulkChecksumTakesACompositeFromTheHead(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef-2"`)
		w.Header().Set("X-Amz-Checksum-Crc32c", "AAAAAA==-2")
		w.Header().Set("X-Amz-Checksum-Type", "COMPOSITE")
	})
	ci, err := fakeModel(t, f, false).headChecksum(context.Background(), BucketObject("b"), "k")
	if err != nil || !ci.Composite || ci.Algorithm != "CRC32C" {
		t.Errorf("%+v, %v", ci, err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}
