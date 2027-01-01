package model

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func uploadTree(t *testing.T, n int) ([]UploadTarget, int64) {
	t.Helper()
	dir := t.TempDir()
	var out []UploadTarget
	var total int64
	for i := range n {
		p := filepath.Join(dir, fmt.Sprintf("f%02d", i))
		body := strings.Repeat("x", i+1)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		out = append(out, UploadTarget{LocalPath: p, RemotePath: fmt.Sprintf("d/f%02d", i), Size: int64(len(body))})
		total += int64(len(body))
	}
	return append(out, UploadTarget{RemotePath: "d/empty/"}), total
}

func uploadModel(t *testing.T, h http.HandlerFunc) *Model {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	region := "us-east-1"
	m, err := NewModel(NewConfig(srv.URL, &region, "AKIDEXAMPLE", "secret", "", true, 0))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A folder used to go up one file at a time, whatever the profile's width.
func TestUploadTargetsRunsSideBySide(t *testing.T) {
	const workers = 4
	var mu sync.Mutex
	got := map[string]int{}
	running := 0
	full := make(chan struct{})
	m := uploadModel(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[strings.TrimPrefix(r.URL.Path, "/b/")] = len(b)
		if running++; running == workers {
			close(full)
		}
		mu.Unlock()
		// The first ones wait for each other: one at a time never gets there.
		select {
		case <-full:
		case <-time.After(5 * time.Second):
			t.Error("the uploads do not overlap")
		}
	})
	targets, total := uploadTree(t, 11)
	var last int64
	var done int
	err := m.UploadTargets(context.Background(), BucketObject("b"), targets, workers, func(sent, all int64, n, count int, _, _ string) {
		if sent < last || n < done || all != total || count != len(targets) {
			t.Errorf("progress %d/%d, %d/%d after %d and %d", sent, all, n, count, last, done)
		}
		last, done = sent, n
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(targets) || last != total || done != len(targets) {
		t.Errorf("%d objects, %d of %d bytes, %d done", len(got), last, total, done)
	}
	if n, ok := got["d/empty/"]; !ok || n != 0 {
		t.Error("the empty folder has no marker")
	}
}

func TestUploadTargetsStopsAtTheFirstFailure(t *testing.T) {
	var mu sync.Mutex
	n := 0
	m := uploadModel(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		n++
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "f00") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		<-r.Context().Done() // the rest are cancelled, not waited for
	})
	targets, _ := uploadTree(t, 40)
	err := m.UploadTargets(context.Background(), BucketObject("b"), targets, 4, nil)
	if err == nil || !strings.Contains(err.Error(), "f00") {
		t.Errorf("err = %v, want the file that was refused", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if n > 4 {
		t.Errorf("%d requests, want no more than were under way", n)
	}
}

// With Go's default of two idle connections per host, every round of a wider
// pool opened most of its connections anew.
func TestConnectionsAreReusedAcrossAPool(t *testing.T) {
	const workers = 8
	var mu sync.Mutex
	conns := map[string]bool{}
	var round sync.WaitGroup
	m := uploadModel(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		conns[r.RemoteAddr] = true
		mu.Unlock()
		round.Done()
		round.Wait() // every request of a round is open at once
	})
	for range 5 {
		round.Add(workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := m.HeadObject(context.Background(), BucketObject("b"), "k"); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	if len(conns) > workers+2 {
		t.Errorf("%d connections for %d at a time", len(conns), workers)
	}
}
