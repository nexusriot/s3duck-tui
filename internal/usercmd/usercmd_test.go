package usercmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadKeepsTheUsableCommands(t *testing.T) {
	p := write(t, `{"commands":[
		{"name":"cat","run":"cat {local}","key":"O"},
		{"name":"","run":"x"},
		{"name":"bad","run":"echo {nope}"},
		{"name":"mode","run":"x","mode":"window"},
		{"name":"cat","run":"again"},
		{"name":"shell vars","run":"echo ${HOME} {a,b} $S3DUCK_URI","mode":"output"}
	]}`)
	cmds, warns := Load(p)
	if len(cmds) != 2 || cmds[0].Name != "cat" || cmds[1].Name != "shell vars" {
		t.Fatalf("commands %+v", cmds)
	}
	if len(warns) != 4 {
		t.Fatalf("warnings %q", warns)
	}
	for _, w := range []string{"no name", "unknown placeholder {nope}", "unknown mode", "used twice"} {
		if !strings.Contains(strings.Join(warns, "\n"), w) {
			t.Errorf("no warning about %q in %q", w, warns)
		}
	}
	if cmds, warns := Load(filepath.Join(t.TempDir(), "missing")); cmds != nil || warns != nil {
		t.Errorf("missing file: %v %v", cmds, warns)
	}
	if _, warns := Load(write(t, `{nope`)); len(warns) != 1 {
		t.Errorf("broken file: %v", warns)
	}
}

func TestExpandQuotesEveryValue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh quoting")
	}
	c := Command{Name: "x", Run: "printf '%s|' {key} {names} ${HOME} {a,b}"}
	v := Values{Targets: []Target{
		{"key": "a b/it's $(rm -rf ~).txt", "name": "it's"},
		{"key": "c", "name": "c"},
	}}
	if _, err := c.Expand(v); err == nil || !strings.Contains(err.Error(), "use {keys}") {
		t.Fatalf("singular over two targets: %v", err)
	}
	v.Targets = v.Targets[:1]
	line, err := c.Expand(v)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", line).Output()
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	want := "a b/it's $(rm -rf ~).txt|it's|" + os.Getenv("HOME") + "|{a,b}|"
	if string(out) != want {
		t.Errorf("got %q want %q", out, want)
	}
}

func TestExpandPluralAndShared(t *testing.T) {
	c := Command{Run: "x {uris} {profile}"}
	v := Values{
		Targets: []Target{{"uri": "s3://b/1"}, {"uri": "s3://b/2"}},
		Shared:  map[string]string{"profile": "prod"},
	}
	line, err := c.Expand(v)
	if err != nil {
		t.Fatal(err)
	}
	if line != "x "+Quote("s3://b/1")+" "+Quote("s3://b/2")+" "+Quote("prod") {
		t.Errorf("line %q", line)
	}
	if _, err := (Command{Run: "x {url}"}).Expand(Values{Targets: []Target{{"uri": "u"}}}); err == nil {
		t.Error("missing value expanded")
	}
	if _, err := (Command{Run: "x {region}"}).Expand(Values{}); err == nil {
		t.Error("missing shared value expanded")
	}
}

func TestUses(t *testing.T) {
	cases := []struct {
		run, name string
		want      bool
	}{
		{"open {local}", "local", true},
		{"open {locals}", "local", true},
		{`duckdb -c "select '$S3DUCK_URL'"`, "url", true},
		{`echo "$S3DUCK_URLS"`, "url", true},
		{"echo {uri}", "url", false},
		{"echo ${local}", "local", false},
	}
	for _, c := range cases {
		if got := (Command{Run: c.run}).Uses(c.name); got != c.want {
			t.Errorf("%q uses %s = %v", c.run, c.name, got)
		}
	}
}

func TestEnv(t *testing.T) {
	v := Values{
		Targets: []Target{{"uri": "s3://b/1", "key": "1"}, {"uri": "s3://b/2", "key": "2"}},
		Shared:  map[string]string{"profile": "p"},
	}
	env := strings.Join(v.Env(), "\x00")
	for _, w := range []string{"S3DUCK_URI=s3://b/1", "S3DUCK_URIS=s3://b/1\ns3://b/2", "S3DUCK_PROFILE=p", "S3DUCK_KEYS=1\n2"} {
		if !strings.Contains(env, w) {
			t.Errorf("env lacks %q: %q", w, env)
		}
	}
}

func TestWaitsDefaultsToTrue(t *testing.T) {
	f := false
	if !(Command{}).Waits() || (Command{Wait: &f}).Waits() {
		t.Error("Waits")
	}
}
