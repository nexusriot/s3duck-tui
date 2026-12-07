package headless

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeTree creates files under dir with an mtime before the fake's
// modTime, so an upload followed by a re-scan is in sync (a real server's
// LastModified is the upload time, which is always later).
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSyncOneWay(t *testing.T) {
	f := newFakeS3(t, "data", "backup")
	conf := writeConfig(t, prof("only", f.srv.URL))
	src := t.TempDir()
	writeTree(t, src, map[string]string{"a.txt": "aaa", "b/c.txt": "cc", ".git/HEAD": "ref"})

	res := run(t, "sync", "-c", conf, "--exclude", ".git", src, "s3://data/site")
	if res.code != 0 {
		t.Fatalf("upload: %+v", res)
	}
	if got := strings.Join(f.keys("data"), ","); got != "site/a.txt,site/b/c.txt" {
		t.Errorf("after upload: %s", got)
	}
	// A second run has nothing to do.
	res = run(t, "sync", "-c", conf, "--exclude", ".git", "--dry-run", src, "s3://data/site/")
	if res.code != 0 || !strings.Contains(res.stdout, "nothing to do") {
		t.Errorf("second pass: %+v", res)
	}

	// --delete: dry run first changes nothing, then the real run removes.
	f.put("data", "site/old.txt", "x")
	res = run(t, "sync", "-c", conf, "--exclude", ".git", "--delete", "--dry-run", src, "s3://data/site/")
	if res.code != 0 || !strings.Contains(res.stdout, "delete old.txt") {
		t.Errorf("dry run: %+v", res)
	}
	if _, ok := f.get("data", "site/old.txt"); !ok {
		t.Fatal("a dry run deleted")
	}
	if res = run(t, "sync", "-c", conf, "--exclude", ".git", "--delete", src, "s3://data/site/"); res.code != 0 {
		t.Fatalf("delete run: %+v", res)
	}
	if _, ok := f.get("data", "site/old.txt"); ok {
		t.Error("old.txt survived --delete")
	}

	// Download, then remote → remote.
	dst := filepath.Join(t.TempDir(), "copy")
	if res = run(t, "sync", "-c", conf, "s3://data/site/", dst); res.code != 0 {
		t.Fatalf("download: %+v", res)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "b", "c.txt")); err != nil || string(b) != "cc" {
		t.Errorf("downloaded b/c.txt: %q %v", b, err)
	}
	if res = run(t, "sync", "-c", conf, "s3://data/site/", "s3://backup/mirror/"); res.code != 0 {
		t.Fatalf("remote: %+v", res)
	}
	if got := strings.Join(f.keys("backup"), ","); got != "mirror/a.txt,mirror/b/c.txt" {
		t.Errorf("after remote sync: %s", got)
	}
}

func TestSyncTwoWay(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	f := newFakeS3(t, "data")
	conf := writeConfig(t, prof("only", f.srv.URL))
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"local.txt": "L"})
	f.put("data", "n/remote.txt", "R")

	if res := run(t, "sync", "-c", conf, "--two-way", dir, "s3://data/n/"); res.code != 0 {
		t.Fatalf("first run: %+v", res)
	}
	if _, ok := f.get("data", "n/local.txt"); !ok {
		t.Error("local.txt not uploaded")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "remote.txt")); err != nil || string(b) != "R" {
		t.Errorf("remote.txt not downloaded: %q %v", b, err)
	}

	// A remote edit comes down; the operands may come in either order.
	f.put("data", "n/remote.txt", "R2")
	res := run(t, "sync", "-c", conf, "--two-way", "--dry-run", "s3://data/n/", dir)
	if res.code != 0 || !strings.Contains(res.stdout, "download remote.txt") || strings.Contains(res.stdout, "First two-way run") {
		t.Fatalf("second plan: %+v", res)
	}
	if res = run(t, "sync", "-c", conf, "--two-way", dir, "s3://data/n/"); res.code != 0 {
		t.Fatalf("second run: %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "remote.txt")); string(b) != "R2" {
		t.Errorf("remote edit not pulled: %q", b)
	}

	// Both sides edit the same file: a conflict, left alone by default.
	f.put("data", "n/local.txt", "remote edit")
	writeTree(t, dir, map[string]string{"local.txt": "local edit!"})
	if err := os.Chtimes(filepath.Join(dir, "local.txt"), time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	res = run(t, "sync", "-c", conf, "--two-way", dir, "s3://data/n/")
	if res.code != 0 || !strings.Contains(res.stderr, "! local.txt") {
		t.Errorf("conflict run: %+v", res)
	}
	if b, _ := f.get("data", "n/local.txt"); b != "remote edit" {
		t.Errorf("a conflict was overwritten remotely: %q", b)
	}
	res = run(t, "sync", "-c", conf, "--two-way", "--conflicts", "local", dir, "s3://data/n/")
	if res.code != 0 {
		t.Fatalf("local wins: %+v", res)
	}
	if b, _ := f.get("data", "n/local.txt"); b != "local edit!" {
		t.Errorf("local did not win: %q", b)
	}
}

func TestSyncJobs(t *testing.T) {
	f := newFakeS3(t, "data")
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"x.txt": "x"})
	job := map[string]any{"name": "site", "direction": "upload", "local": dir, "bucket": "data", "prefix": "www/"}
	conf := writeConfig(t, prof("only", f.srv.URL, "sync_jobs", []any{job}))

	res := run(t, "sync", "-c", conf, "--jobs")
	if res.code != 0 || !strings.HasPrefix(res.stdout, "site\tupload\t") {
		t.Errorf("--jobs: %+v", res)
	}
	if res = run(t, "sync", "-c", conf, "--job", "site"); res.code != 0 {
		t.Fatalf("--job: %+v", res)
	}
	if _, ok := f.get("data", "www/x.txt"); !ok {
		t.Error("the job did not upload")
	}
	if res = run(t, "sync", "-c", conf, "--job", "nope"); res.code != exitFail || !strings.Contains(res.stderr, "it has: site") {
		t.Errorf("unknown job: %+v", res)
	}
	if res = run(t, "sync", "-c", conf, "--job", "site", "--delete"); res.code != exitUsage {
		t.Errorf("--job with its own flags: %+v", res)
	}
}

func TestSyncGuardsAndMistakes(t *testing.T) {
	f := newFakeS3(t, "b")
	f.put("b", "p/k", "v")
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"k": "v"})

	ro := writeConfig(t, prof("ro", f.srv.URL, "read_only", true))
	if res := run(t, "sync", "-c", ro, dir, "s3://b/p/"); res.code != exitFail || !strings.Contains(res.stderr, "read-only") {
		t.Errorf("read-only upload: %+v", res)
	}
	if res := run(t, "sync", "-c", ro, "s3://b/p/", filepath.Join(t.TempDir(), "d")); res.code != 0 {
		t.Errorf("read-only download must work: %+v", res)
	}
	trash := writeConfig(t, prof("safe", f.srv.URL, "trash", true))
	if res := run(t, "sync", "-c", trash, "--delete", dir, "s3://b/p/"); res.code != exitFail || !strings.Contains(res.stderr, "--permanent") {
		t.Errorf("safe-delete --delete: %+v", res)
	}
	if res := run(t, "sync", "-c", trash, "--delete", "--permanent", dir, "s3://b/p/"); res.code != 0 {
		t.Errorf("--permanent: %+v", res)
	}

	conf := writeConfig(t, prof("only", f.srv.URL))
	for _, args := range [][]string{
		{dir, dir},    // two local directories
		{"s3://b/p/"}, // one operand
		{"--two-way", "s3://b/a/", "s3://b/c/"},
		{"--conflicts", "newer", dir, "s3://b/p/"}, // not two-way
		{"--exclude", "re:(", dir, "s3://b/p/"},
		{"s3://b/p/", "s3://b/p/sub/"}, // overlapping
	} {
		if res := run(t, "sync", append([]string{"-c", conf}, args...)...); res.code != exitUsage {
			t.Errorf("%v: status %d (%s)", args, res.code, res.stderr)
		}
	}
}

// A sync's deletes on S3 go out as one DeleteObjects request, not one DELETE
// per key: forty stale keys cost one round trip.
func TestSyncDeleteIsBatched(t *testing.T) {
	f := newFakeS3(t, "data")
	conf := writeConfig(t, prof("only", f.srv.URL))
	src := t.TempDir()
	writeTree(t, src, map[string]string{"keep.txt": "k"})
	if res := run(t, "sync", "-c", conf, src, "s3://data/site/"); res.code != 0 {
		t.Fatalf("upload: %+v", res)
	}
	for i := 0; i < 40; i++ {
		f.put("data", "site/stale/"+strings.Repeat("x", i+1), "x")
	}
	f.resetCalls()
	if res := run(t, "sync", "-c", conf, "--delete", src, "s3://data/site/"); res.code != 0 {
		t.Fatalf("delete run: %+v", res)
	}
	if b, d := f.count("BULKDELETE"), f.count("DELETE"); b != 1 || d != 0 {
		t.Errorf("40 deletes: %d DeleteObjects, %d DELETE; want 1 and 0", b, d)
	}
	if got := strings.Join(f.keys("data"), ","); got != "site/keep.txt" {
		t.Errorf("left %s", got)
	}
}
