package headless

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The flag table feeds three scripts. It must name what parse takes, and
// what the command's own help lists.
func TestCompletionFlagsMatchTheCommands(t *testing.T) {
	help := regexp.MustCompile(`(?m)^\s+(?:-(\w), |    )--([a-z-]+)`)
	for _, c := range Commands {
		if commandDocs[c] == "" {
			t.Errorf("%s has no completion help", c)
		}
		table := map[string]string{}
		for _, f := range flagsFor(c) {
			table[f.long] = f.short
			val := map[string]string{"expires": "1h", "depth": "1", "larger": "1k", "smaller": "1k", "newer": "1d", "older": "1d", "tail": "5", "interval": "1s"}[f.long]
			for _, name := range []string{"-" + f.short, "--" + f.long} {
				if name == "-" {
					continue
				}
				args := []string{name}
				if f.arg != "" {
					args = append(args, val)
				}
				if _, err := parse(c, args); err != nil {
					t.Errorf("%s %v: %v", c, args, err)
				}
			}
		}
		for _, m := range help.FindAllStringSubmatch(CommandUsage("x", c), -1) {
			if short, ok := table[m[2]]; !ok || short != m[1] {
				t.Errorf("%s --help lists -%s/--%s; the completion table has %v", c, m[1], m[2], ok)
			}
			delete(table, m[2])
		}
		for f := range table {
			t.Errorf("%s --help does not list --%s", c, f)
		}
	}
}

func TestCompleteLocations(t *testing.T) {
	f := newFakeS3(t, "data", "database", "other")
	f.put("data", "logs/a.log", "a")
	f.put("data", "logs/b.log", "b")
	f.put("data", "logo.png", "l")
	f.put("data", "odd\nname", "o")
	conf := writeConfig(t, prof("one", f.srv.URL), prof("two", f.srv.URL))
	for in, want := range map[string]string{
		"s3://dat":        "s3://data/\ns3://database/\n",
		"s3://data/lo":    "s3://data/logs/\ns3://data/logo.png\n",
		"s3://data/logs/": "s3://data/logs/a.log\ns3://data/logs/b.log\n",
		"s3://data/o":     "", // a newline cannot be completed
		"s3://none/":      "",
		"notauri":         "",
	} {
		res := run(t, "__complete", "-c", conf, "-p", "one", "--", in)
		if res.stdout != want || res.stderr != "" || res.code != 0 {
			t.Errorf("%s: %+v, want %q", in, res, want)
		}
	}
	// Ambiguous profile, bad flag, no config: silence, not an error on the
	// user's command line.
	for _, args := range [][]string{{"-c", conf, "s3://"}, {"--bogus"}, {"-c", "/nonexistent", "s3://"}, nil} {
		if res := run(t, "__complete", args...); res.stdout+res.stderr != "" || res.code != 0 {
			t.Errorf("%v: %+v", args, res)
		}
	}
}

func TestCompleteGivesUpOnASlowEndpoint(t *testing.T) {
	block := make(chan struct{})
	conf := writeConfig(t, prof("slow", hangingServer(t, block)))
	start := time.Now()
	res := run(t, "__complete", "-c", conf, "s3://")
	close(block)
	if took := time.Since(start); took > completeTimeout+time.Second || res.stdout+res.stderr != "" {
		t.Errorf("took %v: %+v", took, res)
	}
}

func TestProfilesNeverPrintsKeys(t *testing.T) {
	conf := writeConfig(t,
		prof("prod", "https://user:hunter2@s3.example.com", "read_only", true, "secret_key", "TOPSECRET", "access_key", "AKID"),
		prof("open data", "https://s3.example.com", "anonymous", true))
	res := run(t, "profiles", "-c", conf)
	want := "prod\thttps://user:xxxxx@s3.example.com\tread-only\nopen data\thttps://s3.example.com\tanonymous\n"
	if res.stdout != want {
		t.Errorf("got %q (%s)", res.stdout, res.stderr)
	}
	js := run(t, "profiles", "--json", "-c", conf)
	if !strings.Contains(js.stdout, `{"name":"prod","endpoint":"https://user:xxxxx@s3.example.com","region":"us-east-1","read_only":true,"anonymous":false}`) {
		t.Errorf("json: %s", js.stdout)
	}
	if out := res.stdout + js.stdout; strings.Contains(out, "TOPSECRET") || strings.Contains(out, "AKID") || strings.Contains(out, "hunter2") {
		t.Errorf("a credential was printed: %s", out)
	}
	if res := run(t, "completion", "tcsh"); res.code != exitUsage {
		t.Errorf("tcsh: %+v", res)
	}
}

// stubDir puts an s3duck-tui on PATH that answers as the real one would and
// writes shell's script beside it.
func stubDir(t *testing.T, shell string) (dir, script string) {
	t.Helper()
	dir = t.TempDir()
	stub := `#!/bin/sh
echo "$@" >>` + dir + `/calls
case "$1" in
profiles) printf 'prod\thttps://x\t\nmy data\thttps://y\tread-only\n' ;;
__complete) printf 's3://data/logs/\ns3://data/logo one.png\n' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "s3duck-tui"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := completionScript(&out, shell); err != nil {
		t.Fatal(err)
	}
	script = filepath.Join(dir, "script")
	if err := os.WriteFile(script, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, script
}

func shellOut(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "HOME="+dir, "XDG_CONFIG_HOME="+dir, "XDG_DATA_HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
	return string(out)
}

func TestBashCompletion(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	dir, script := stubDir(t, "bash")
	for line, want := range map[string]string{
		"s3duck-tui pre":                         "presign",
		"s3duck-tui sync --conf":                 "--conflicts|--config",
		"s3duck-tui sync --conflicts l":          "leave|local",
		"s3duck-tui ls -p ":                      `prod|my\ data`,
		"s3duck-tui --theme gr":                  "gruvbox",
		"s3duck-tui completion f":                "fish",
		"s3duck-tui ls s3://data/lo":             `//data/logs/|//data/logo\ one.png`,
		`s3duck-tui cat -p my\ data s3://data/l`: `//data/logs/|//data/logo\ one.png`,
		"s3duck-tui ls --profile=prod s3://":     `//data/logs/|//data/logo\ one.png`,
		"s3duck-tui ls ":                         "s3://",
		"s3duck-tui cp ":                         "", // local files, bash's own
	} {
		got := shellOut(t, dir, "bash", "--norc", "-c", `source "$1"; COMP_LINE=$2; COMP_POINT=${#2}; _s3duck_tui; IFS='|'; printf %s "${COMPREPLY[*]}"`, "x", script, line)
		if got != want {
			t.Errorf("%q offers %q, want %q", line, got, want)
		}
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if !strings.Contains(string(calls), "__complete -p my data -- s3://data/l\n") || !strings.Contains(string(calls), "__complete -p prod -- s3://\n") {
		t.Errorf("the profile was not passed on:\n%s", calls)
	}
}

func TestFishCompletion(t *testing.T) {
	if _, err := exec.LookPath("fish"); err != nil {
		t.Skip("no fish")
	}
	dir, script := stubDir(t, "fish")
	for line, want := range map[string]string{
		"s3duck-tui pre":                "presign",
		"s3duck-tui sync --conflicts l": "leave local",
		"s3duck-tui ls -p ":             "my data prod",
		"s3duck-tui completion f":       "fish",
		"s3duck-tui ls s3://data/lo":    "s3://data/logo one.png s3://data/logs/",
	} {
		out := shellOut(t, dir, "fish", "--no-config", "-c", `source $argv[1]; complete -C $argv[2]`, script, line)
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			word, _, _ := strings.Cut(l, "\t")
			got = append(got, word)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q offers %q, want %q", line, got, want)
		}
	}
}

func TestZshCompletion(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	dir, script := stubDir(t, "zsh")
	shellOut(t, dir, "zsh", "-f", "-c", `autoload -U compinit && compinit -u -d "$1/dump" && source "$2" && (( $+_comps[s3duck-tui] ))`, "x", dir, script)
}
