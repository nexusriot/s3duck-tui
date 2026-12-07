package headless

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// profileJSON writes a config file with one profile per entry, each pointing
// at url, and returns its path.
func writeConfig(t *testing.T, profiles ...map[string]any) string {
	t.Helper()
	data, err := json.Marshal(profiles)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func prof(name, url string, extra ...any) map[string]any {
	m := map[string]any{
		"name": name, "base_url": url, "region": "us-east-1",
		"access_key": "ak", "secret_key": "sk",
	}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i].(string)] = extra[i+1]
	}
	return m
}

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, cmd string, args ...string) result {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	var out, errb bytes.Buffer
	code := Run("s3duck-tui", cmd, args, Env{Stdout: &out, Stderr: &errb, Getenv: os.Getenv})
	return result{code, out.String(), errb.String()}
}

func TestParse(t *testing.T) {
	o, err := parse("cp", []string{"-r", "a", "--profile=prod", "s3://b/", "-n", "-q"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.recursive || !o.noClobber || !o.quiet || o.profile != "prod" || len(o.args) != 2 {
		t.Errorf("%+v", o)
	}
	if _, err := parse("cat", []string{"-r", "s3://b/k"}); err == nil {
		t.Error("cat accepted -r")
	}
	if _, err := parse("ls", []string{"--nope"}); err == nil {
		t.Error("unknown flag accepted")
	}
	o, err = parse("presign", []string{"--expires", "7d", "--qr", "s3://b/k"})
	if err != nil || o.expires != 7*24*time.Hour || !o.qr {
		t.Errorf("%+v %v", o, err)
	}
	if o.expires == 0 {
		t.Error("no default expiry")
	}
	o, _ = parse("presign", []string{"s3://b/k"})
	if o.expires != time.Hour {
		t.Errorf("default expiry %v", o.expires)
	}
	// "--" ends the flags: a key that starts with a dash is an operand.
	o, err = parse("rm", []string{"--", "-weird"})
	if err != nil || len(o.args) != 1 || o.args[0] != "-weird" {
		t.Errorf("%+v %v", o, err)
	}
}

func TestParseExpiry(t *testing.T) {
	good := map[string]time.Duration{"15m": 15 * time.Minute, "12h": 12 * time.Hour, "7d": 168 * time.Hour, "1h30m": 90 * time.Minute}
	for in, want := range good {
		if got, err := parseExpiry(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0", "-1h", "xd", "1.5d", "07d", "soon"} {
		if _, err := parseExpiry(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestSafeRel(t *testing.T) {
	for _, ok := range []string{"a.txt", "dir/b.txt", "a/./b"} {
		if _, err := safeRel(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "../x", "a/../../x", "/", "."} {
		if _, err := safeRel(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestIsCommand(t *testing.T) {
	for _, c := range Commands {
		if !IsCommand(c) {
			t.Errorf("%s", c)
		}
		if _, ok := specs[c]; !ok {
			t.Errorf("%s has no flag spec", c)
		}
	}
	if IsCommand("s3://b/") || IsCommand("--help") {
		t.Error("non-command accepted")
	}
}

func TestUsageMistakesExitTwo(t *testing.T) {
	f := newFakeS3(t, "b")
	conf := writeConfig(t, prof("a", f.srv.URL), prof("b", f.srv.URL))
	cases := [][]string{
		{"ls", "-c", conf, "s3://b/"},            // two profiles, none chosen
		{"cat", "-c", conf, "-p", "a"},           // no operand
		{"cp", "-c", conf, "-p", "a", "x", "y"},  // local → local
		{"ls", "-c", conf, "-p", "nope"},         // unknown profile
		{"ls", "-c", "/nonexistent/config.json"}, // missing --config
		{"presign", "-c", conf, "-p", "a", "--expires", "8d", "s3://b/k"},
	}
	for _, args := range cases {
		res := run(t, args[0], args[1:]...)
		if res.code != exitUsage {
			t.Errorf("%v: status %d (%s)", args, res.code, res.stderr)
		}
	}
	if res := run(t, "cp", "--help"); res.code != 0 || !strings.Contains(res.stdout, "Usage: s3duck-tui cp") {
		t.Errorf("--help: %+v", res)
	}
}

func TestLsCatAndRm(t *testing.T) {
	f := newFakeS3(t, "data", "logs")
	f.put("data", "readme.txt", "hello")
	f.put("data", "dir/a.txt", "aaa")
	f.put("data", "dir/sub/b.txt", "bb")
	conf := writeConfig(t, prof("only", f.srv.URL))

	res := run(t, "ls", "-c", conf)
	if res.code != 0 || !strings.Contains(res.stdout, "data") || !strings.Contains(res.stdout, "logs") {
		t.Fatalf("ls buckets: %+v", res)
	}
	res = run(t, "ls", "-c", conf, "s3://data/")
	if res.code != 0 || !strings.Contains(res.stdout, "PRE dir/") || !strings.Contains(res.stdout, "5 readme.txt") {
		t.Errorf("ls root: %+v", res)
	}
	// A folder named without its slash is still the folder.
	res = run(t, "ls", "-c", conf, "s3://data/dir")
	if !strings.Contains(res.stdout, "PRE sub/") || !strings.Contains(res.stdout, "3 a.txt") {
		t.Errorf("ls dir: %+v", res)
	}
	res = run(t, "ls", "-c", conf, "-r", "s3://data/dir/")
	if !strings.Contains(res.stdout, "dir/sub/b.txt") || strings.Contains(res.stdout, "readme") {
		t.Errorf("ls -r: %+v", res)
	}
	res = run(t, "cat", "-c", conf, "s3://data/dir/a.txt")
	if res.code != 0 || res.stdout != "aaa" {
		t.Errorf("cat: %+v", res)
	}

	if res = run(t, "rm", "-c", conf, "s3://data/missing"); res.code != exitFail || !strings.Contains(res.stderr, "no such object") {
		t.Errorf("rm missing: %+v", res)
	}
	if res = run(t, "rm", "-c", conf, "s3://data/dir/"); res.code != exitUsage {
		t.Errorf("rm folder without -r: %+v", res)
	}
	if res = run(t, "rm", "-c", conf, "-r", "s3://data/"); res.code != exitFail {
		t.Errorf("rm bucket root: %+v", res)
	}
	if res = run(t, "rm", "-c", conf, "-r", "s3://data/dir"); res.code != 0 {
		t.Fatalf("rm -r: %+v", res)
	}
	if got := f.keys("data"); len(got) != 1 || got[0] != "readme.txt" {
		t.Errorf("after rm -r: %v", got)
	}
	if res = run(t, "rm", "-c", conf, "-q", "s3://data/readme.txt"); res.code != 0 || res.stderr != "" {
		t.Errorf("rm -q: %+v", res)
	}
}

func TestGuards(t *testing.T) {
	f := newFakeS3(t, "b")
	f.put("b", "k", "v")
	ro := writeConfig(t, prof("ro", f.srv.URL, "read_only", true))
	for _, args := range [][]string{
		{"rm", "-c", ro, "s3://b/k"},
		{"cp", "-c", ro, "s3://b/k", "s3://b/k2"},
		{"presign", "-c", ro, "--put", "s3://b/k"},
	} {
		res := run(t, args[0], args[1:]...)
		if res.code != exitFail || !strings.Contains(res.stderr, "read-only") {
			t.Errorf("%v: %+v", args, res)
		}
	}
	trash := writeConfig(t, prof("safe", f.srv.URL, "trash", true))
	if res := run(t, "rm", "-c", trash, "s3://b/k"); res.code != exitFail || !strings.Contains(res.stderr, "--permanent") {
		t.Errorf("trash profile: %+v", res)
	}
	if res := run(t, "rm", "-c", trash, "--permanent", "s3://b/k"); res.code != 0 {
		t.Errorf("--permanent: %+v", res)
	}
	if _, ok := f.get("b", "k"); ok {
		t.Error("object survived --permanent")
	}
}

func TestCopyAllDirections(t *testing.T) {
	f := newFakeS3(t, "src", "dst")
	f.put("src", "docs/a.txt", "alpha")
	f.put("src", "docs/deep/b.txt", "beta")
	f.put("src", "evil/../../escape.txt", "nope")
	conf := writeConfig(t, prof("only", f.srv.URL))

	// s3 → local, one object into a directory.
	dir := t.TempDir()
	if res := run(t, "cp", "-c", conf, "s3://src/docs/a.txt", dir); res.code != 0 {
		t.Fatalf("download: %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "alpha" {
		t.Errorf("downloaded %q", b)
	}
	// -n leaves an existing file alone.
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("mine"), 0o600)
	if res := run(t, "cp", "-c", conf, "-n", "s3://src/docs/a.txt", dir); res.code != 0 || !strings.Contains(res.stderr, "skip") {
		t.Errorf("no-clobber: %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "mine" {
		t.Errorf("-n overwrote: %q", b)
	}

	// s3 → local, recursive; the traversal key is refused, the rest land.
	tree := t.TempDir()
	res := run(t, "cp", "-c", conf, "-r", "s3://src/", tree)
	if res.code != exitFail || !strings.Contains(res.stderr, "leaves the destination") {
		t.Errorf("recursive download with a bad key: %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(tree, "docs", "deep", "b.txt")); string(b) != "beta" {
		t.Errorf("deep file: %q", b)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(tree), "escape.txt")); err == nil {
		t.Error("a key escaped the destination directory")
	}

	// local → s3, recursive, keeping the tree.
	up := t.TempDir()
	_ = os.MkdirAll(filepath.Join(up, "x", "y"), 0o755)
	_ = os.WriteFile(filepath.Join(up, "x", "y", "z.txt"), []byte("zed"), 0o600)
	_ = os.WriteFile(filepath.Join(up, "top.txt"), []byte("top"), 0o600)
	if res := run(t, "cp", "-c", conf, up, "s3://dst/in/"); res.code != exitUsage {
		t.Errorf("directory without -r: %+v", res)
	}
	if res := run(t, "cp", "-c", conf, "-r", up, "s3://dst/in"); res.code != 0 {
		t.Fatalf("upload -r: %+v", res)
	}
	if v, _ := f.get("dst", "in/x/y/z.txt"); v != "zed" {
		t.Errorf("uploaded %q; keys %v", v, f.keys("dst"))
	}
	// local → s3, one file to a folder keeps its name.
	if res := run(t, "cp", "-c", conf, filepath.Join(up, "top.txt"), "s3://dst/"); res.code != 0 {
		t.Fatalf("upload: %+v", res)
	}
	if v, _ := f.get("dst", "top.txt"); v != "top" {
		t.Errorf("top.txt = %q", v)
	}

	// s3 → s3, one object and a prefix.
	if res := run(t, "cp", "-c", conf, "s3://src/docs/a.txt", "s3://dst/copied.txt"); res.code != 0 {
		t.Fatalf("copy: %+v", res)
	}
	if v, _ := f.get("dst", "copied.txt"); v != "alpha" {
		t.Errorf("copied %q", v)
	}
	if res := run(t, "cp", "-c", conf, "-r", "s3://src/docs", "s3://dst/backup/"); res.code != 0 {
		t.Fatalf("copy -r: %+v", res)
	}
	if v, _ := f.get("dst", "backup/deep/b.txt"); v != "beta" {
		t.Errorf("copy -r: keys %v", f.keys("dst"))
	}
	if res := run(t, "cp", "-c", conf, "-r", "s3://src/docs/", "s3://src/docs/inner/"); res.code != exitFail {
		t.Errorf("copy into itself: %+v", res)
	}
	// cp to "-" is cat.
	if res := run(t, "cp", "-c", conf, "-q", "s3://src/docs/a.txt", "-"); res.stdout != "alpha" {
		t.Errorf("cp to stdout: %+v", res)
	}
}

func TestPresign(t *testing.T) {
	f := newFakeS3(t, "b")
	conf := writeConfig(t, prof("only", f.srv.URL))
	res := run(t, "presign", "-c", conf, "--expires", "15m", "s3://b/file.bin")
	if res.code != 0 || !strings.HasPrefix(res.stdout, f.srv.URL+"/b/file.bin?") || !strings.Contains(res.stdout, "X-Amz-Expires=900") {
		t.Errorf("presign: %+v", res)
	}
	res = run(t, "presign", "-c", conf, "--put", "--qr", "s3://b/up.bin")
	lines := strings.Split(strings.TrimRight(res.stdout, "\n"), "\n")
	if res.code != 0 || len(lines) < 10 || !strings.Contains(lines[0], "\x1b[30;107m") || !strings.Contains(lines[len(lines)-1], "X-Amz-Signature=") {
		t.Errorf("presign --put --qr: code %d, %d lines", res.code, len(lines))
	}
	if res := run(t, "presign", "-c", conf, "s3://b/dir/"); res.code != exitUsage {
		t.Errorf("folder link: %+v", res)
	}
}

func runIn(t *testing.T, stdin string, cmd string, args ...string) result {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	var out, errb bytes.Buffer
	env := Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(stdin), Getenv: os.Getenv}
	code := Run("s3duck-tui", cmd, args, env)
	return result{code, out.String(), errb.String()}
}

// A failed S3 call reads as what it means, with the object it was about,
// not as the SDK's "operation error … RequestID … HostID" line.
func TestErrorsReadAsTheirMeaning(t *testing.T) {
	f := newFakeS3(t, "data")
	f.put("data", "a.txt", "a")
	conf := writeConfig(t, prof("only", f.srv.URL))

	cases := []struct {
		args []string
		want string
	}{
		{[]string{"cat", "-c", conf, "s3://data/missing"}, "s3://data/missing: no such object"},
		{[]string{"cp", "-c", conf, "s3://data/missing", t.TempDir()}, "s3://data/missing: no such object"},
		{[]string{"cp", "-c", conf, "s3://data/missing", "s3://data/b"}, "s3://data/missing: no such object"},
		{[]string{"ls", "-c", conf, "s3://nobucket/"}, "s3://nobucket/: no such bucket"},
	}
	for _, c := range cases {
		res := run(t, c.args[0], c.args[1:]...)
		if res.code != exitFail || !strings.Contains(res.stderr, c.want) {
			t.Errorf("%v: want %q in %+v", c.args, c.want, res)
		}
		for _, noise := range []string{"RequestID", "operation error", "StatusCode"} {
			if strings.Contains(res.stderr, noise) {
				t.Errorf("%v: SDK noise %q in %q", c.args, noise, res.stderr)
			}
		}
	}
}

// ls of a path that holds nothing fails, so a script can test for a key; an
// empty bucket root and an empty folder (a marker object) do not.
func TestLsOfNothingFails(t *testing.T) {
	f := newFakeS3(t, "data", "empty")
	f.put("data", "dir/a.txt", "a")
	f.put("data", "blank/", "")
	conf := writeConfig(t, prof("only", f.srv.URL))

	for _, args := range [][]string{
		{"s3://data/nope"},
		{"s3://data/nope/"},
		{"s3://data/dir/a.tx"},
		{"-r", "s3://data/nope/"},
	} {
		res := run(t, "ls", append([]string{"-c", conf}, args...)...)
		if res.code != exitFail || !strings.Contains(res.stderr, "nothing at") {
			t.Errorf("ls %v: %+v", args, res)
		}
	}
	for _, args := range [][]string{
		{"s3://empty/"},
		{"-r", "s3://empty/"},
		{"s3://data/blank/"},
		{"s3://data/dir/a.txt"},
	} {
		if res := run(t, "ls", append([]string{"-c", conf}, args...)...); res.code != 0 {
			t.Errorf("ls %v: %+v", args, res)
		}
	}
}

// cp - s3://… uploads stdin, the counterpart of cp s3://… - .
func TestCopyFromStdin(t *testing.T) {
	f := newFakeS3(t, "b")
	conf := writeConfig(t, prof("only", f.srv.URL))

	if res := runIn(t, "piped body", "cp", "-c", conf, "-", "s3://b/in/piped.txt"); res.code != 0 || !strings.Contains(res.stderr, "stdin → s3://b/in/piped.txt") {
		t.Fatalf("cp -: %+v", res)
	}
	if got, _ := f.get("b", "in/piped.txt"); got != "piped body" {
		t.Errorf("stored %q", got)
	}
	if res := runIn(t, "other", "cp", "-c", conf, "-n", "-", "s3://b/in/piped.txt"); res.code != 0 || !strings.Contains(res.stderr, "skip") {
		t.Errorf("-n: %+v", res)
	}
	if got, _ := f.get("b", "in/piped.txt"); got != "piped body" {
		t.Errorf("-n replaced the object: %q", got)
	}
	for _, args := range [][]string{
		{"-", "s3://b/in/"},
		{"-", "s3://b"},
		{"-r", "-", "s3://b/x"},
	} {
		if res := runIn(t, "x", "cp", append([]string{"-c", conf}, args...)...); res.code != exitUsage {
			t.Errorf("cp %v: %+v", args, res)
		}
	}
	ro := writeConfig(t, prof("ro", f.srv.URL, "read_only", true))
	if res := runIn(t, "x", "cp", "-c", ro, "-", "s3://b/ro.txt"); res.code != exitFail || !strings.Contains(res.stderr, "read-only") {
		t.Errorf("read-only: %+v", res)
	}
}

// A recursive upload does not follow symlinks, and says which it skipped.
func TestRecursiveUploadNamesSkippedSymlinks(t *testing.T) {
	f := newFakeS3(t, "b")
	conf := writeConfig(t, prof("only", f.srv.URL))
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "real", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	res := run(t, "cp", "-c", conf, "-r", dir, "s3://b/t/")
	if res.code != 0 || !strings.Contains(res.stderr, "link (a symlink; not followed)") {
		t.Errorf("%+v", res)
	}
	if got := f.keys("b"); strings.Join(got, ",") != "t/real/f" {
		t.Errorf("keys %v", got)
	}
	// -q silences the note like any other progress line.
	if res := run(t, "cp", "-c", conf, "-q", "-r", dir, "s3://b/u/"); res.stderr != "" {
		t.Errorf("-q: %q", res.stderr)
	}
}

// A recursive copy with -n lists the destination once instead of asking
// about every key, and rm -r deletes what one listing found: the round trips
// a run costs are part of what it promises.
func TestRecursiveCommandsListOnce(t *testing.T) {
	f := newFakeS3(t, "b")
	conf := writeConfig(t, prof("only", f.srv.URL))
	up := t.TempDir()
	for i := 0; i < 20; i++ {
		_ = os.WriteFile(filepath.Join(up, fmt.Sprintf("f%02d.txt", i)), []byte("x"), 0o600)
	}
	if res := run(t, "cp", "-c", conf, "-q", "-r", up, "s3://b/up/"); res.code != 0 {
		t.Fatalf("upload: %+v", res)
	}
	f.resetCalls()
	if res := run(t, "cp", "-c", conf, "-q", "-r", "-n", up, "s3://b/up/"); res.code != 0 {
		t.Fatalf("upload -n: %+v", res)
	}
	if h, p := f.count("HEAD"), f.count("PUT"); h != 0 || p != 0 {
		t.Errorf("upload -n over an identical tree: %d HEAD, %d PUT; want 0 and 0 (one listing)", h, p)
	}
	f.resetCalls()
	if res := run(t, "cp", "-c", conf, "-q", "-r", "-n", "s3://b/up/", "s3://b/copy/"); res.code != 0 {
		t.Fatalf("s3 copy -n: %+v", res)
	}
	if h := f.count("HEAD"); h != 0 {
		t.Errorf("s3 copy -n: %d HEAD; want 0", h)
	}
	if c := f.count("COPY"); c != 20 {
		t.Errorf("s3 copy -n: %d COPY; want 20", c)
	}
	f.resetCalls()
	if res := run(t, "rm", "-c", conf, "-q", "-r", "s3://b/up/"); res.code != 0 {
		t.Fatalf("rm -r: %+v", res)
	}
	if l, d := f.count("LIST"), f.count("BULKDELETE"); l != 1 || d != 1 {
		t.Errorf("rm -r of 20 keys: %d LIST, %d DeleteObjects; want 1 and 1", l, d)
	}
	if len(f.keys("b")) != 20 {
		t.Errorf("left %v; want only copy/", f.keys("b"))
	}
}

// An empty directory survives a recursive upload and download as a folder
// marker, as it does through the TUI.
func TestRecursiveCopyKeepsEmptyDirectories(t *testing.T) {
	f := newFakeS3(t, "b")
	conf := writeConfig(t, prof("only", f.srv.URL))
	up := t.TempDir()
	_ = os.MkdirAll(filepath.Join(up, "empty", "deeper"), 0o755)
	_ = os.WriteFile(filepath.Join(up, "a.txt"), []byte("a"), 0o600)
	if res := run(t, "cp", "-c", conf, "-q", "-r", up, "s3://b/t/"); res.code != 0 {
		t.Fatalf("upload: %+v", res)
	}
	if _, ok := f.get("b", "t/empty/deeper/"); !ok {
		t.Errorf("no marker for the empty directory: %v", f.keys("b"))
	}
	if _, ok := f.get("b", "t/empty/"); ok {
		t.Errorf("a non-empty directory got a marker: %v", f.keys("b"))
	}
	down := t.TempDir()
	if res := run(t, "cp", "-c", conf, "-q", "-r", "s3://b/t/", down); res.code != 0 {
		t.Fatalf("download: %+v", res)
	}
	if st, err := os.Stat(filepath.Join(down, "empty", "deeper")); err != nil || !st.IsDir() {
		t.Errorf("the empty directory did not come back: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(down, "a.txt")); string(b) != "a" {
		t.Errorf("a.txt = %q", b)
	}
}

// A recursive copy moves several objects at once (transfer_workers), and
// every one of them still arrives.
func TestRecursiveCopyRunsInParallel(t *testing.T) {
	f := newFakeS3(t, "b")
	var mu sync.Mutex
	inFlight, peak := 0, 0
	f.hold = func(r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Has("list-type") {
			return
		}
		mu.Lock()
		inFlight++
		if inFlight > peak {
			peak = inFlight
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
	}
	for i := 0; i < 12; i++ {
		f.put("b", fmt.Sprintf("p/k%02d", i), fmt.Sprintf("v%d", i))
	}
	conf := writeConfig(t, prof("only", f.srv.URL, "transfer_workers", 3))
	down := t.TempDir()
	if res := run(t, "cp", "-c", conf, "-q", "-r", "s3://b/p/", down); res.code != 0 {
		t.Fatalf("download: %+v", res)
	}
	for i := 0; i < 12; i++ {
		if b, _ := os.ReadFile(filepath.Join(down, fmt.Sprintf("k%02d", i))); string(b) != fmt.Sprintf("v%d", i) {
			t.Errorf("k%02d = %q", i, b)
		}
	}
	if peak < 2 || peak > 3 {
		t.Errorf("peak concurrent GETs = %d; want 2..3 (transfer_workers 3)", peak)
	}
}

// A key carrying an escape sequence is shown escaped, never interpreted:
// printed to a terminal it could rewrite the user's screen.
func TestEscapeControls(t *testing.T) {
	cases := map[string]string{
		"plain/ünï 😀.txt":    "plain/ünï 😀.txt",
		"esc-\x1b[31mred":    `esc-\x1b[31mred`,
		"new\nline\ttab\x7f": `new\nline\ttab\x7f`,
		"c1-\u009b31m":       `c1-\x9b31m`,
	}
	for in, want := range cases {
		if got := escapeControls(in); got != want {
			t.Errorf("escapeControls(%q) = %q, want %q", in, got, want)
		}
	}
	if got := escapeLines("plan:\n  upload \x1b]0;pwned\x07"); got != "plan:\n  upload \\x1b]0;pwned\\x07" {
		t.Errorf("escapeLines = %q", got)
	}
	// Not a terminal (a pipe, a buffer): the key is written exactly.
	r := &runner{}
	if got := r.outText("a\x1bb"); got != "a\x1bb" {
		t.Errorf("outText to a non-terminal = %q", got)
	}
}
