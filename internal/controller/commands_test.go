package controller

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/usercmd"
)

func TestBindCommandsTakesKeysWithAWarning(t *testing.T) {
	km := loadKeymap("/nonexistent/keys.json")
	km.bindCommands([]usercmd.Command{
		{Name: "open", Run: "x", Key: "O"},
		{Name: "steal", Run: "x", Key: "P"},          // preview's key
		{Name: "leader", Run: "x", LeaderKey: "q"},   // free
		{Name: "broken", Run: "x", Key: "Ctrl+Down"}, // refused
	})
	if id, _ := km.lookup(tcell.NewEventKey(tcell.KeyRune, 'O', 0)); id != commandAction(0) {
		t.Errorf("O → %q", id)
	}
	if id, _ := km.lookup(tcell.NewEventKey(tcell.KeyRune, 'P', 0)); id != commandAction(1) {
		t.Errorf("P → %q", id)
	}
	if id, _ := km.lookupLeader(tcell.NewEventKey(tcell.KeyRune, 'q', 0)); id != commandAction(2) {
		t.Errorf(", q → %q", id)
	}
	w := strings.Join(km.warnings, "\n")
	if !strings.Contains(w, `"steal" takes key "P" from preview`) || !strings.Contains(w, `"broken"`) {
		t.Errorf("warnings %q", km.warnings)
	}
	help := strings.Join(km.helpLines(), "\n")
	if !strings.Contains(help, "run: open") || strings.Contains(help, "preview (read-only)") {
		t.Errorf("help lines:\n%s", help)
	}
}

func TestCommandValuesForObjectsAndFolders(t *testing.T) {
	c := newTestController()
	c.pane().Enter(model.BucketObject("b"), "dir/", "")
	v := c.commandValues([]commandTarget{
		{bucket: "b", key: "dir/a b.txt"},
		{bucket: "b", key: "dir/sub/"},
		{bucket: "other"},
	})
	if v.Shared["prefix"] != "dir/" {
		t.Errorf("prefix %q", v.Shared["prefix"])
	}
	want := []usercmd.Target{
		{"bucket": "b", "key": "dir/a b.txt", "uri": "s3://b/dir/a b.txt", "name": "a b.txt"},
		{"bucket": "b", "key": "dir/sub/", "uri": "s3://b/dir/sub/", "name": "sub"},
		{"bucket": "other", "key": "", "uri": "s3://other/", "name": "other"},
	}
	for i, w := range want {
		for k, val := range w {
			if v.Targets[i][k] != val {
				t.Errorf("target %d %s = %q, want %q", i, k, v.Targets[i][k], val)
			}
		}
	}
	local := c.commandValues([]commandTarget{{local: "/tmp/x/file.txt"}})
	if local.Targets[0]["local"] != "/tmp/x/file.txt" || local.Targets[0]["name"] != "file.txt" {
		t.Errorf("local target %v", local.Targets[0])
	}
	if _, ok := local.Targets[0]["uri"]; ok {
		t.Error("a local file got an s3:// URI")
	}
}

func TestCommandEnvCredentialsOnlyWhenAsked(t *testing.T) {
	region := "eu-west-1"
	mdl, err := model.NewModel(model.Config{Url: "http://minio:9000", AccessKey: "AK", SecretKey: "SK", Region: &region})
	if err != nil {
		t.Fatal(err)
	}
	v := usercmd.Values{Targets: []usercmd.Target{{"uri": "s3://b/k"}}}

	env := strings.Join(commandEnv(usercmd.Command{}, v, mdl), "\n")
	if strings.Contains(env, "AWS_SECRET_ACCESS_KEY=SK") {
		t.Error("credentials exported without being asked for")
	}
	if !strings.Contains(env, "S3DUCK_URI=s3://b/k") {
		t.Error("S3DUCK_URI missing")
	}
	env = strings.Join(commandEnv(usercmd.Command{Credentials: true}, v, mdl), "\n")
	for _, w := range []string{"AWS_ACCESS_KEY_ID=AK", "AWS_SECRET_ACCESS_KEY=SK", "AWS_ENDPOINT_URL=http://minio:9000", "AWS_REGION=eu-west-1"} {
		if !strings.Contains(env, w) {
			t.Errorf("env lacks %s", w)
		}
	}
	mdl.Cf = &model.Config{AWSProfile: "sso-dev"}
	env = strings.Join(commandEnv(usercmd.Command{Credentials: true}, v, mdl), "\n")
	if !strings.Contains(env, "AWS_PROFILE=sso-dev") || strings.Contains(env, "AWS_ENDPOINT_URL=") {
		t.Errorf("delegating profile env:\n%s", env)
	}
}

func TestTailBuffer(t *testing.T) {
	tail := &tailBuffer{max: 4}
	tail.Write([]byte("abc"))
	tail.Write([]byte("defg"))
	if tail.String() != "defg" || !tail.cut {
		t.Errorf("tail %q cut %v", tail.String(), tail.cut)
	}
	head := &tailBuffer{max: 4, head: true}
	head.Write([]byte("abc"))
	head.Write([]byte("defg"))
	if head.String() != "abcd" || !head.cut {
		t.Errorf("head %q cut %v", head.String(), head.cut)
	}
}

func TestCommandFailureWording(t *testing.T) {
	err := exec.Command("/bin/sh", "-c", "exit 3").Run()
	if got := commandFailure(err, "  oops\n").Error(); got != "exited with status 3:\noops" {
		t.Errorf("got %q", got)
	}
	if got := commandFailure(errors.New("x"), "").Error(); got != "x" {
		t.Errorf("got %q", got)
	}
}

func TestStartupWarningsTitleNamesTheFile(t *testing.T) {
	load := usercmd.Path("/home/u") + ": unexpected end of JSON input (no commands loaded)"
	bind := usercmd.FileName + `: "open" takes key "P" from preview`
	keys := "/home/u/.config/s3duck-tui/keys.json: bad chord"
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{keys}, "Keymap"},
		{[]string{load}, "Commands (commands.json)"},
		{[]string{bind}, "Commands (commands.json)"},
		{[]string{keys, bind}, "Keymap and commands"},
	} {
		if got := startupWarningsTitle(c.in); got != c.want {
			t.Errorf("%q → %q, want %q", c.in, got, c.want)
		}
	}
}

// The UI callback runs after the worker has returned; the old code read
// ctx.Err() there, after its own deferred cancel, and so always saw a
// cancellation — a command's output was never shown.
func TestFinishWaitReportsCancellationAsOfTheWorkersEnd(t *testing.T) {
	var queued []func()
	do := func(f func()) { queued = append(queued, f) }

	ctx, cancel := context.WithCancel(context.Background())
	got := "unset"
	finishWait(ctx, cancel, do, func(canceled bool) { got = fmt.Sprint(canceled) })
	if ctx.Err() == nil {
		t.Error("finishWait did not release the context")
	}
	queued[0]() // the UI goroutine gets to it later
	if got != "false" {
		t.Errorf("a finished, uncancelled run reported canceled=%s", got)
	}

	ctx, cancel = context.WithCancel(context.Background())
	cancel() // the user pressed Cancel while it ran
	finishWait(ctx, cancel, do, func(canceled bool) { got = fmt.Sprint(canceled) })
	queued[1]()
	if got != "true" {
		t.Errorf("a cancelled run reported canceled=%s", got)
	}
}
