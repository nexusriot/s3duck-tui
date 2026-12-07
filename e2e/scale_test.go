//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// TestScaleMarkedFiles drives the marked-file flows at a size the ordinary
// scenarios never reach: S3DUCK_E2E_SCALE files (it skips without one; 1050
// crosses the 1000-key DeleteObjects limit) plus a key holding an ESC, which
// a DeleteObjects body cannot carry. Each phase checks every key and body on
// the server, and logs its wall time — and, with S3DUCK_E2E_STATS set to a
// counting proxy's base URL, the requests it cost.
//
// It is slow by design (minutes, against a remote server) and so opt-in.
func TestScaleMarkedFiles(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("S3DUCK_E2E_SCALE"))
	if n <= 0 {
		t.Skip("set S3DUCK_E2E_SCALE to the number of files")
	}
	const phaseTimeout = 40 * time.Minute
	stats := os.Getenv("S3DUCK_E2E_STATS")

	s := newStore(t)
	want := map[string]string{} // name → body
	for i := 0; i < n; i++ {
		want[fmt.Sprintf("f%05d.txt", i)] = fmt.Sprintf("body %d", i)
	}
	want["esc-\x1b[1m.txt"] = "escape"
	seed(t, s, "src/", want)

	h := newHome(t)
	p := h.profile(s.name, "src/")
	p.Trash = true
	h.writeProfiles(p)

	u := startTUI(t, h)
	u.openProfile(s.name, "src/")
	u.waitFor("f00000.txt")

	phase := func(name string, run func(), done ...string) {
		t.Helper()
		if stats != "" {
			resp, err := http.Post(stats+"/__reset?tag=scale/"+name, "text/plain", nil)
			if err == nil {
				resp.Body.Close()
			}
		}
		start := time.Now()
		run()
		deadline := time.Now().Add(phaseTimeout)
		for {
			scr := u.screen()
			all := true
			for _, d := range done {
				all = all && strings.Contains(scr, d)
			}
			if all {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: timed out waiting for %q; last screen:\n%s", name, done, scr)
			}
			time.Sleep(200 * time.Millisecond)
		}
		took := time.Since(start)
		line := ""
		if stats != "" {
			if resp, err := http.Get(stats + "/__stats"); err == nil {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				line = strings.Join(strings.Fields(string(b)), " ")
			}
		}
		t.Logf("PHASE %-10s %7.1fs  %s", name, took.Seconds(), line)
		u.press("Enter") // dismiss the report
	}
	under := func(prefix string) map[string]string {
		m := map[string]string{}
		for k, v := range want {
			m[prefix+k] = v
		}
		return m
	}
	total := n + 1
	markAll := func() {
		u.press("C-s")
		u.waitFor(fmt.Sprintf("Selected: %d", total))
	}

	// 1. Move every file to dst/ (Ctrl+T).
	markAll()
	phase("move", func() {
		u.press("C-t")
		u.waitFor("Destination prefix")
		u.press("Tab", "C-u")
		u.typeText("dst/")
		u.press("Tab", "Enter")
	}, "Move complete.")
	s.expectBodies("", under("dst/"))

	// 2. Undo it.
	u.waitGone("Move complete.")
	phase("undo", func() {
		u.press("u")
		u.waitFor("Undo Move of")
		u.press("Enter")
	}, "Undo complete.", fmt.Sprintf("OK: %d", total))
	s.expectBodies("", under("src/"))

	// 3. Batch rename every file.
	u.waitGone("Undo complete.")
	u.press("r") // re-list: the rows are the pre-undo ones until then
	markAll()
	phase("rename", func() {
		u.press("C-r")
		u.waitFor(fmt.Sprintf("Batch rename %d items", total))
		u.press("C-u")
		u.typeText("r-{name}{ext}")
		u.press("Tab", "Tab", "Tab", "Enter")
	}, "Rename complete.")
	renamed := map[string]string{}
	for k, v := range want {
		renamed["src/r-"+k] = v
	}
	s.expectBodies("", renamed)

	// 4. Safe delete every file into the trash.
	u.waitGone("Rename complete.")
	u.press("r")
	markAll()
	phase("trash", func() {
		u.press("DC")
		u.waitFor(fmt.Sprintf("Delete %d item(s)?", total))
		u.press("Enter")
	}, "Delete complete.")
	trashed := s.keys(".s3duck-trash/")
	if len(trashed) != total || len(s.keys("src/")) != 0 {
		t.Fatalf("after the safe delete: %d in the trash, %d left in src/", len(trashed), len(s.keys("src/")))
	}
	stamp := trashed[0][:strings.Index(trashed[0], "src/")]

	// 5. Restore them all from the trash.
	u.waitGone("Delete complete.")
	u.press("g", "C-u")
	u.typeText("s3://" + s.name + "/" + stamp + "src/")
	u.press("Enter")
	u.waitFor("r-f00000.txt")
	markAll()
	phase("restore", func() {
		u.press("R")
	}, "Restore complete.", fmt.Sprintf("Done: %d", total))
	s.expectBodies("", renamed)
	if left := s.keys(".s3duck-trash/"); len(left) != 0 {
		t.Errorf("%d objects left in the trash", len(left))
	}

	// 6. A bulk metadata edit (m) of every file: a HEAD and a copy in place
	// each, with no bulk form in the API, so what it can save is wall time.
	u.waitGone("Restore complete.")
	u.press("g", "C-u")
	u.typeText("s3://" + s.name + "/src/")
	u.press("Enter")
	u.waitFor("r-f00000.txt")
	markAll()
	phase("metadata", func() {
		u.press("m")
		u.waitFor("Content-Type (blank: keep)")
		u.typeText("text/x-scale")
		u.press("BTab", "BTab", "Enter") // Cancel, then Apply
		u.waitFor(fmt.Sprintf("Change %d object(s)", total))
		u.press("Enter")
	}, "Batch complete.", fmt.Sprintf("Done: %d of %d", total, total))
	for _, k := range []string{"src/r-f00000.txt", fmt.Sprintf("src/r-f%05d.txt", n-1), "src/r-esc-\x1b[1m.txt"} {
		meta, err := s.m.HeadObject(context.Background(), s.bucket, k)
		if err != nil || meta.ContentType != "text/x-scale" {
			t.Errorf("%q: Content-Type %q, %v", k, meta.ContentType, err)
		}
	}
	s.expectBodies("", renamed)
}

// seed writes files under prefix, sixteen at a time.
func seed(t *testing.T, s *store, prefix string, files map[string]string) {
	t.Helper()
	type kv struct{ k, v string }
	ch := make(chan kv)
	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range ch {
				_, err := s.m.Client.PutObject(context.Background(), &s3.PutObjectInput{
					Bucket: aws.String(s.name), Key: aws.String(prefix + f.k), Body: strings.NewReader(f.v),
				})
				if err != nil {
					t.Errorf("seeding %q: %v", f.k, err) // Errorf: this is not the test goroutine
				}
			}
		}()
	}
	for k, v := range files {
		ch <- kv{k, v}
	}
	close(ch)
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

// expectBodies is expect for a large set: the exact keys, and every body.
func (s *store) expectBodies(prefix string, want map[string]string) {
	s.t.Helper()
	got := s.keys(prefix)
	if len(got) != len(want) {
		s.t.Fatalf("%d keys under %q, want %d", len(got), prefix, len(want))
	}
	for _, k := range got {
		if _, ok := want[k]; !ok {
			s.t.Fatalf("unexpected key %q", k)
		}
	}
	var mu sync.Mutex
	var bad []string
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for k, v := range want {
		wg.Add(1)
		sem <- struct{}{}
		go func(k, v string) {
			defer wg.Done()
			defer func() { <-sem }()
			if body, ok := s.get(k); !ok || body != v {
				mu.Lock()
				bad = append(bad, fmt.Sprintf("%q=%q", k, body))
				mu.Unlock()
			}
		}(k, v)
	}
	wg.Wait()
	if len(bad) > 0 {
		s.t.Fatalf("%d bodies wrong, e.g. %v", len(bad), bad[:min(3, len(bad))])
	}
}
