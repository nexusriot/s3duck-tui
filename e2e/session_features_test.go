//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
)

// The scenarios for the 2026-12 round: custom commands, the theme switcher,
// the log preview, two-way sync, saved sync jobs, and the headless stat / du /
// find / mv / sync — each through the real binary against a real server.

// cli runs a headless command and fails unless it exits with want.
func cli(t *testing.T, h *home, want int, args ...string) (string, string) {
	t.Helper()
	out, errOut, code := headless(t, h, nil, args...)
	if code != want {
		t.Fatalf("%v: exit %d, want %d\nstdout: %s\nstderr: %s", args, code, want, out, errOut)
	}
	return out, errOut
}

func TestHeadlessStatDuFindMv(t *testing.T) {
	s := newStore(t)
	s.put("logs/2026/a.log", "aaaa")
	s.put("logs/2026/b.txt", "bb")
	s.put("logs/old.log", "o")
	h := newHome(t)
	h.writeProfiles(h.profile("", ""))
	b := "s3://" + s.name

	out, _ := cli(t, h, 0, "stat", "--json", b+"/logs/2026/a.log")
	var st struct {
		URI  string `json:"uri"`
		Size int64  `json:"size"`
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil || st.Size != 4 || st.ETag == "" || !strings.HasSuffix(st.URI, "/logs/2026/a.log") {
		t.Errorf("stat --json: %v %+v\n%s", err, st, out)
	}

	out, _ = cli(t, h, 0, "du", b+"/logs/")
	if !strings.Contains(out, "(total)") || !strings.Contains(out, "logs/2026/") {
		t.Errorf("du: %s", out)
	}
	out, _ = cli(t, h, 0, "find", "--name", "*.log", "--json", b+"/logs/")
	if n := strings.Count(strings.TrimSpace(out), "\n") + 1; n != 2 || strings.Contains(out, "b.txt") {
		t.Errorf("find --name *.log: %d lines\n%s", n, out)
	}
	out, _ = cli(t, h, 0, "find", "--larger", "1", b+"/logs/")
	if strings.Contains(out, "old.log") || !strings.Contains(out, "b.txt") {
		t.Errorf("find --larger 1: %s", out)
	}

	cli(t, h, 0, "mv", "-r", b+"/logs/2026/", b+"/archive/")
	s.expect("", map[string]string{"archive/a.log": "aaaa", "archive/b.txt": "bb", "logs/old.log": "o"})
	if _, errOut := cli(t, h, 1, "stat", b+"/logs/2026/a.log"); !strings.Contains(errOut, "no such object") {
		t.Errorf("stat after mv: %s", errOut)
	}
}

// Wrong credentials are named as such, not as a request-ID line.
func TestHeadlessExplainsRefusedCredentials(t *testing.T) {
	s := newStore(t)
	s.put("k", "v")
	h := newHome(t)
	p := h.profile("", "")
	p.SecretKey = "not-the-secret"
	h.writeProfiles(p)
	_, errOut := cli(t, h, 1, "cat", "s3://"+s.name+"/k")
	if !strings.Contains(errOut, "SignatureDoesNotMatch") && !strings.Contains(errOut, "refused") {
		t.Errorf("bad secret: %s", errOut)
	}
	if strings.Contains(errOut, "RequestID") {
		t.Errorf("the SDK's request-ID line leaked: %s", errOut)
	}
}

func TestHeadlessSync(t *testing.T) {
	s := newStore(t)
	s.put("site/stale.txt", "remove me")
	h := newHome(t)
	h.file("src/index.html", "<p>hi</p>")
	h.file("src/css/a.css", "body{}")
	h.file("src/.git/HEAD", "ref")
	src := filepath.Join(h.dir, "src")
	b := "s3://" + s.name
	p := h.profile("", "")
	p.SyncJobs = []cfg.SyncJob{{Name: "pull", Direction: "download", Local: "~/pulled", Bucket: s.name, Prefix: "site/"}}
	h.writeProfiles(p)

	out, _ := cli(t, h, 0, "sync", "--dry-run", "--delete", "--exclude", ".git", src, b+"/site/")
	if !strings.Contains(out, "create index.html") || !strings.Contains(out, "delete stale.txt") || strings.Contains(out, "HEAD") {
		t.Errorf("dry run plan:\n%s", out)
	}
	if _, ok := s.get("site/index.html"); ok {
		t.Fatal("a dry run wrote")
	}
	cli(t, h, 0, "sync", "--delete", "--exclude", ".git", src, b+"/site/")
	s.expect("site/", map[string]string{"site/index.html": "<p>hi</p>", "site/css/a.css": "body{}"})
	if out, _ = cli(t, h, 0, "sync", "--dry-run", "--exclude", ".git", src, b+"/site/"); !strings.Contains(out, "nothing to do") {
		t.Errorf("second pass is not in sync:\n%s", out)
	}

	// S3 → S3 and a saved download job.
	cli(t, h, 0, "sync", b+"/site/", b+"/mirror/")
	s.expect("mirror/", map[string]string{"mirror/index.html": "<p>hi</p>", "mirror/css/a.css": "body{}"})
	if out, _ = cli(t, h, 0, "sync", "--jobs"); !strings.HasPrefix(out, "pull\tdownload\t") {
		t.Errorf("--jobs: %q", out)
	}
	cli(t, h, 0, "sync", "--job", "pull")
	if got, _ := readFile(t, filepath.Join(h.dir, "pulled", "css", "a.css")); got != "body{}" {
		t.Errorf("job pull: a.css = %q", got)
	}
	if _, errOut := cli(t, h, 2, "sync", "--job", "pull", "--delete"); !strings.Contains(errOut, "--job takes") {
		t.Errorf("--job with flags: %s", errOut)
	}

	// Two-way: a first run settles both sides; a later remote edit comes
	// down; an edit on both sides is a conflict and is left alone.
	notes := filepath.Join(h.dir, "notes")
	h.file("notes/mine.txt", "M")
	s.put("notes/theirs.txt", "T")
	cli(t, h, 0, "sync", "--two-way", notes, b+"/notes/")
	if got, _ := readFile(t, filepath.Join(notes, "theirs.txt")); got != "T" {
		t.Errorf("two-way pull: %q", got)
	}
	if _, ok := s.get("notes/mine.txt"); !ok {
		t.Error("two-way push: mine.txt missing")
	}
	s.put("notes/theirs.txt", "T, edited remotely")
	out, _ = cli(t, h, 0, "sync", "--two-way", "--dry-run", b+"/notes/", notes)
	if !strings.Contains(out, "download theirs.txt") || strings.Contains(out, "First two-way run") || strings.Contains(out, "mine.txt") {
		t.Errorf("two-way second plan:\n%s", out)
	}
	cli(t, h, 0, "sync", "--two-way", notes, b+"/notes/")
	if got, _ := readFile(t, filepath.Join(notes, "theirs.txt")); got != "T, edited remotely" {
		t.Errorf("two-way remote edit: %q", got)
	}
	time.Sleep(1100 * time.Millisecond) // a visibly newer local mtime
	h.file("notes/mine.txt", "M, edited locally")
	s.put("notes/mine.txt", "M, edited remotely too")
	_, errOut := cli(t, h, 0, "sync", "--two-way", notes, b+"/notes/")
	if !strings.Contains(errOut, "! mine.txt") {
		t.Errorf("two-way conflict not listed:\n%s", errOut)
	}
	if got, _ := s.get("notes/mine.txt"); got != "M, edited remotely too" {
		t.Errorf("a left-alone conflict was overwritten: %q", got)
	}
}

// The sync form's Save job…, then `, j` runs the job (plan, Apply) and the
// command line sees the same job.
func TestSyncJobSavedAndRunFromTheTUI(t *testing.T) {
	s := newStore(t)
	s.put("seed.txt", "seed")
	h := newHome(t)
	h.file("site/index.html", "<h1>job</h1>")
	local := filepath.Join(h.dir, "site")
	h.writeProfiles(h.profile(s.name, ""))

	u := startTUI(t, h)
	u.openProfile(s.name, "")
	u.waitFor("seed.txt")

	u.press("C-e")
	u.waitFor("Sync — this pane")
	u.press("Tab", "C-u") // → local directory
	u.typeText(local)
	// local → bucket → prefix → delete → checksum → exclude → conflicts →
	// Preview → Save job…
	u.press("Tab", "Tab", "Tab", "Tab", "Tab", "Tab", "Tab", "Tab", "Enter")
	u.waitFor("Save sync job", "Job name")
	u.press("C-u")
	u.typeText("site")
	u.press("Tab", "Enter") // → Save
	u.waitFor(`sync job "site" saved`)
	u.press("Escape") // the form stays open behind the prompt; close it
	u.waitGone("Sync — this pane")

	var saved []*cfg.Config
	if err := json.Unmarshal(mustRead(t, h.configPath()), &saved); err != nil || len(saved) != 1 ||
		len(saved[0].SyncJobs) != 1 || saved[0].SyncJobs[0].Name != "site" || saved[0].SyncJobs[0].Local != local {
		t.Fatalf("config after Save job: %v\n%s", err, mustRead(t, h.configPath()))
	}

	u.typeText(",")
	u.typeText("j")
	u.waitFor("Sync jobs", "site")
	u.press("Enter")
	u.waitFor("Sync plan", "index.html")
	u.press("Enter") // Apply
	u.waitFor("Sync complete.")
	u.press("Enter")
	s.expect("", map[string]string{"seed.txt": "seed", "index.html": "<h1>job</h1>"})

	if out, _ := cli(t, h, 0, "sync", "--job", "site", "--dry-run"); !strings.Contains(out, "nothing to do") {
		t.Errorf("the saved job from the command line:\n%s", out)
	}
}

// Two-way from the TUI shares its history with the command line.
func TestTwoWaySyncInTheTUISharesItsHistory(t *testing.T) {
	s := newStore(t)
	s.put("theirs.txt", "T")
	h := newHome(t)
	h.file("pair/mine.txt", "M")
	local := filepath.Join(h.dir, "pair")
	h.writeProfiles(h.profile(s.name, ""))

	u := startTUI(t, h)
	u.openProfile(s.name, "")
	u.waitFor("theirs.txt")
	u.press("C-e")
	u.waitFor("Sync — this pane")
	u.press("Enter", "Down", "Down", "Down", "Enter") // direction: two-way
	u.waitFor("two-way")
	u.press("Tab", "C-u")
	u.typeText(local)
	u.press("Tab", "Tab", "Tab", "Tab", "Tab", "Tab", "Tab", "Enter") // → Preview
	u.waitFor("Two-way sync plan", "upload mine.txt", "download theirs.txt")
	u.press("Enter") // Apply
	u.waitFor("Sync complete.")
	u.press("Enter")

	s.expect("", map[string]string{"theirs.txt": "T", "mine.txt": "M"})
	if got, _ := readFile(t, filepath.Join(local, "theirs.txt")); got != "T" {
		t.Errorf("theirs.txt locally: %q", got)
	}
	out, _ := cli(t, h, 0, "sync", "--two-way", "--dry-run", local, "s3://"+s.name+"/")
	if !strings.Contains(out, "nothing to do") || strings.Contains(out, "First two-way run") {
		t.Errorf("the command line did not see the TUI's two-way history:\n%s", out)
	}
}

// commands.json: an output-mode command shows what it printed, with the
// placeholders and S3DUCK_* filled; a terminal-mode one runs with the TUI
// suspended and comes back.
func TestCustomCommands(t *testing.T) {
	s := newStore(t)
	s.put("a b.txt", "hello from s3")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))
	marker := filepath.Join(h.dir, "terminal-ran")
	cmds := `{"commands": [
	  {"name": "Show", "key": "O", "mode": "output", "run": "echo uri=$S3DUCK_URI; cat {local}"},
	  {"name": "Touch", "key": "K", "wait": false, "run": "printf %s {name} > '` + marker + `'"}
	]}`
	h.file(".config/s3duck-tui/commands.json", cmds)

	u := startTUI(t, h)
	u.openProfile(s.name, "")
	u.waitFor("a b.txt")
	u.highlight("a b.txt")
	u.typeText("O")
	u.waitFor("uri=s3://"+s.name+"/a b.txt", "hello from s3")
	u.press("Escape")
	u.waitGone("hello from s3")

	u.typeText("K")
	deadline := time.Now().Add(waitTimeout)
	for {
		if got, ok := readFile(t, marker); ok && got == "a b.txt" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the terminal command did not run")
		}
		time.Sleep(100 * time.Millisecond)
	}
	u.waitFor("a b.txt") // back in the TUI
	u.quit()
}

// , T previews a theme and s saves the choice to theme.json.
func TestThemeSwitcherSaves(t *testing.T) {
	s := newStore(t)
	s.put("a.txt", "a")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))
	u := startTUI(t, h)
	u.openProfile(s.name, "")
	u.waitFor("a.txt")
	u.typeText(",")
	u.typeText("T")
	u.waitFor("Theme — Enter", "(current)")
	u.press("Down")
	u.typeText("s")
	u.waitGone("Theme — Enter")
	path := filepath.Join(h.dir, ".config", "s3duck-tui", "theme.json")
	var f struct {
		Theme string `json:"theme"`
	}
	if err := json.Unmarshal(mustRead(t, path), &f); err != nil || f.Theme == "" || f.Theme == "default" {
		t.Errorf("theme.json after s: %v %+v", err, f)
	}
}

// P on an S3 server access log shows columns, not raw lines.
func TestLogPreview(t *testing.T) {
	s := newStore(t)
	line := `79a59df900b949e55d96a1e698fbacedfd6e09d98eacf8f8d5218e7cd47ef2be awsexamplebucket1 [06/Feb/2019:00:00:38 +0000] 192.0.2.3 arn:aws:iam::123456789012:user/alice 3E57427F3EXAMPLE REST.GET.OBJECT photos/cat.jpg "GET /awsexamplebucket1/photos/cat.jpg HTTP/1.1" 200 - 113 113 7 6 "-" "S3Console/0.4" - s9lzHYrFp76ZVxRcpX9= SigV4 ECDHE-RSA-AES128-GCM-SHA256 AuthHeader awsexamplebucket1.s3.us-west-1.amazonaws.com TLSV1.2 - -`
	s.put("access.log", line+"\n"+strings.Replace(line, " 200 ", " 403 ", 1)+"\n")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))
	u := startTUI(t, h)
	u.openProfile(s.name, "")
	u.waitFor("access.log")
	u.highlight("access.log")
	u.typeText("P")
	u.waitFor("S3 access log", "Operation", "REST.GET.OBJECT", "alice")
	u.typeText("r")
	u.waitFor("79a59df900b949e5")
	u.press("Escape")
}

// A broken commands.json does not stop the app; the warning is logged.
func TestBrokenCommandsFileIsAWarning(t *testing.T) {
	s := newStore(t)
	s.put("a.txt", "a")
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))
	h.file(".config/s3duck-tui/commands.json", `{"commands": [{"name": "x"`)
	u := startTUI(t, h)
	// The warning is shown once at startup, named after the right file.
	u.waitFor("Commands (commands.json)", "no commands loaded")
	u.press("Enter")
	u.waitGone("no commands loaded")
	u.openProfile(s.name, "")
	u.waitFor("a.txt")
	u.quit()
	log, _ := readFile(t, filepath.Join(h.stateDir(), "s3duck-tui", "activity.log"))
	if !strings.Contains(log, "commands.json") {
		t.Errorf("activity log does not mention the broken commands.json:\n%s", log)
	}
	_ = os.Remove(filepath.Join(h.dir, ".config", "s3duck-tui", "commands.json"))
}
