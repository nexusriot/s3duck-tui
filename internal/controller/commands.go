package controller

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/cli"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/profile"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/usercmd"
)

// User commands (commands.json): external programs run on the highlighted or
// marked objects. The template language and its quoting are in
// internal/usercmd; what is here is resolving the targets, fetching what a
// command reads (a presigned URL, a local copy) and running it in one of the
// three modes.

// commandActionPrefix names the action a command is bound to in the keymap:
// "cmd:" plus its position in commands.json.
const commandActionPrefix = "cmd:"

// commandOutputMax caps what an output-mode command may print into the panel.
const commandOutputMax = 1 << 20

// commandTailMax is how much of a background command's output is kept for a
// failure report.
const commandTailMax = 4 << 10

// commandURLTTL is how long a presigned {url} lives.
const commandURLTTL = time.Hour

func commandAction(i int) actionID { return actionID(fmt.Sprintf("%s%d", commandActionPrefix, i)) }

// bindCommands adds each command's keys to the keymap. A key another action
// already has is taken over, with a warning, as a keys.json rebinding would;
// one that does not parse is reported and left unbound.
func (k *keymap) bindCommands(cmds []usercmd.Command) {
	for i, cmd := range cmds {
		for _, b := range []struct {
			chord  string
			leader bool
		}{{cmd.Key, false}, {cmd.LeaderKey, true}} {
			if strings.TrimSpace(b.chord) == "" {
				continue
			}
			if _, err := parseChord(b.chord); err != nil {
				k.warnings = append(k.warnings, fmt.Sprintf("%s: %q key %q: %v", usercmd.FileName, cmd.Name, b.chord, err))
				continue
			}
			ns := k.direct
			if b.leader {
				ns = k.leader
			}
			if prev, taken := ns[normalizeChord(b.chord)]; taken {
				k.warnings = append(k.warnings, fmt.Sprintf("%s: %q takes key %q from %s", usercmd.FileName, cmd.Name, b.chord, prev))
			}
			k.bind(b.leader, b.chord, commandAction(i), "run: "+cmd.Name)
		}
	}
}

// commandTarget is one object a command runs on, resolved on the UI
// goroutine.
type commandTarget struct {
	obj    *model.Object
	bucket string
	// key is the object's key, or the folder's prefix; empty for a bucket.
	key string
	// local is the file itself when the pane is a local directory.
	local string
}

// commandTargets are the marked items, or the highlighted one.
func (c *Controller) commandTargets() ([]commandTarget, error) {
	pane := c.pane()
	names := c.selectedNames()
	if len(names) == 0 {
		if n := c.getSelectedObjectName(); n != "" && n != ".." {
			names = []string{n}
		}
	}
	bucket := ""
	if b := pane.Bucket(); b != nil && b.Key != nil {
		bucket = *b.Key
	}
	var out []commandTarget
	for _, n := range names {
		o, ok := pane.Lookup(n)
		if !ok || o == nil || o.Key == nil {
			continue
		}
		t := commandTarget{obj: o, bucket: bucket}
		switch {
		case pane.IsLocal():
			if o.FullPath != nil {
				t.local = *o.FullPath
			}
		case o.Ot == model.Bucket:
			t.bucket = *o.Key
		case o.FullPath != nil:
			t.key = *o.FullPath
		}
		out = append(out, t)
	}
	return out, nil
}

// commandValues builds what a template can name. Values that cost a request
// or a download ({url}, {local}) are left out here and filled by fetchExtras,
// off the UI goroutine, only for a command that uses them.
func (c *Controller) commandValues(targets []commandTarget) usercmd.Values {
	v := usercmd.Values{Shared: map[string]string{}}
	if c.activeConfig != nil {
		v.Shared["profile"] = c.activeConfig.Name
	}
	if c.model != nil && c.model.Cf != nil {
		if c.model.Cf.Url != "" {
			v.Shared["endpoint"] = c.model.Cf.Url
		}
		if c.model.Cf.Region != nil && *c.model.Cf.Region != "" {
			v.Shared["region"] = *c.model.Cf.Region
		}
	}
	if !c.pane().IsLocal() && c.pane().Bucket() != nil {
		v.Shared["prefix"] = c.pane().Path()
	}
	for _, t := range targets {
		tv := usercmd.Target{}
		switch {
		case t.local != "":
			tv["local"] = t.local
			tv["name"] = filepath.Base(t.local)
		default:
			tv["bucket"] = t.bucket
			tv["key"] = t.key
			tv["uri"] = cli.FormatS3URI(t.bucket, t.key)
			if t.key == "" {
				tv["name"] = t.bucket
			} else {
				tv["name"] = path.Base(strings.TrimSuffix(t.key, "/"))
			}
		}
		v.Targets = append(v.Targets, tv)
	}
	return v
}

// commandEnv is the environment a command runs with: the app's own, the
// S3DUCK_* values, and — only when the command asks — the profile's
// credentials in the variables the AWS CLI and SDKs read.
func commandEnv(cmd usercmd.Command, v usercmd.Values, mdl *model.Model) []string {
	env := append(os.Environ(), v.Env()...)
	if !cmd.Credentials || mdl == nil || mdl.Cf == nil {
		return env
	}
	cf := mdl.Cf
	switch {
	case cf.Anonymous:
		env = append(env, "AWS_NO_SIGN_REQUEST=true")
	case cf.AWSProfile != "":
		env = append(env, "AWS_PROFILE="+cf.AWSProfile)
	default:
		// Asked of the client, not read from the profile: the secret key may
		// come from a command or the keyring. Already cached by now.
		ctx, cancel := context.WithTimeout(context.Background(), profile.SecretTimeout)
		keys, err := mdl.CurrentCredentials(ctx)
		cancel()
		if err != nil {
			break // the command's own "no credentials" says it
		}
		env = append(env, "AWS_ACCESS_KEY_ID="+keys.AccessKeyID, "AWS_SECRET_ACCESS_KEY="+keys.SecretAccessKey)
		if keys.SessionToken != "" {
			env = append(env, "AWS_SESSION_TOKEN="+keys.SessionToken)
		}
	}
	if cf.Url != "" && !mdl.IsAWSEndpoint() {
		env = append(env, "AWS_ENDPOINT_URL="+cf.Url, "AWS_ENDPOINT_URL_S3="+cf.Url)
	}
	if cf.Region != nil && *cf.Region != "" {
		env = append(env, "AWS_REGION="+*cf.Region, "AWS_DEFAULT_REGION="+*cf.Region)
	}
	return env
}

// RunCommand runs user command i on the marked items or the highlighted one.
func (c *Controller) RunCommand(i int) {
	if i < 0 || i >= len(c.commands) {
		return
	}
	cmd := c.commands[i]
	targets, err := c.commandTargets()
	if err != nil {
		c.error(cmd.Name, err)
		return
	}
	v := c.commandValues(targets)
	mdl := c.model
	local := c.pane().IsLocal()

	needURL, needLocal := cmd.Uses("url"), cmd.Uses("local")
	if needURL && local {
		c.error(cmd.Name, fmt.Errorf("{url} needs an object; this pane is a local directory"))
		return
	}
	if (needURL || needLocal) && !local {
		for _, t := range targets {
			if t.key == "" || strings.HasSuffix(t.key, "/") {
				c.error(cmd.Name, fmt.Errorf("%s is a folder or a bucket; {url} and {local} need objects", cli.FormatS3URI(t.bucket, t.key)))
				return
			}
		}
	}
	// Expanded once now, before anything is fetched, so a template that
	// cannot be filled (a singular placeholder over three marked items) is
	// refused before a download starts. The placeholders still to come are
	// stood in for.
	probe := v
	if (needURL || needLocal) && !local {
		probe.Targets = make([]usercmd.Target, len(v.Targets))
		for j, t := range v.Targets {
			cp := usercmd.Target{}
			for k, val := range t {
				cp[k] = val
			}
			cp["url"], cp["local"] = "-", "-"
			probe.Targets[j] = cp
		}
	}
	if _, err := cmd.Expand(probe); err != nil {
		c.error(cmd.Name, err)
		return
	}

	if !(needURL || needLocal) || local {
		c.launchCommand(cmd, v, mdl)
		return
	}

	wait, modal, ctx, cancel := c.cancellableWait("Preparing " + cmd.Name + "...")
	go func() {
		err := c.fetchExtras(ctx, mdl, targets, v, needURL, needLocal, func(s string) {
			c.shell.Do(func() { modal.SetText(s) })
		})
		finishWait(ctx, cancel, c.shell.Do, func(canceled bool) {
			wait.Close()
			if canceled {
				return
			}
			if err != nil {
				c.error(cmd.Name, err)
				return
			}
			c.launchCommand(cmd, v, mdl)
		})
	}()
}

// finishWait ends a worker that ran behind a cancellable wait: it notes
// whether the user cancelled, releases the context, and only then queues ui
// with that answer. Reading ctx.Err() inside the queued callback instead was
// always "cancelled" — the worker's deferred cancel() had run by the time the
// UI goroutine got there — so a command's output, and any error fetching its
// {url} / {local}, was silently dropped.
func finishWait(ctx context.Context, cancel context.CancelFunc, do func(func()), ui func(canceled bool)) {
	canceled := ctx.Err() != nil
	cancel()
	do(func() { ui(canceled) })
}

// fetchExtras fills {url} and {local} into v's targets.
func (c *Controller) fetchExtras(ctx context.Context, mdl *model.Model, targets []commandTarget, v usercmd.Values,
	needURL, needLocal bool, status func(string)) error {
	var dir string
	for i, t := range targets {
		b := model.BucketObject(t.bucket)
		if needURL {
			u, err := mdl.PresignGetURL(b, t.key, commandURLTTL)
			if err != nil {
				return fmt.Errorf("presigning %s: %w", t.key, err)
			}
			v.Targets[i]["url"] = u
		}
		if !needLocal {
			continue
		}
		if dir == "" {
			d, err := os.MkdirTemp("", "s3duck-cmd-*")
			if err != nil {
				return err
			}
			c.rememberCommandTemp(d)
			dir = d
		}
		status(fmt.Sprintf("Fetching %s (%d of %d)...", path.Base(t.key), i+1, len(targets)))
		// Each target in its own subdirectory, so two objects with one base
		// name do not collide, and the file keeps its name for the program
		// that opens it.
		sub := filepath.Join(dir, fmt.Sprint(i))
		if err := os.Mkdir(sub, 0o700); err != nil {
			return err
		}
		name := path.Base(t.key)
		if name == "." || name == "/" || name == ".." || name == "" {
			name = "object"
		}
		dst := filepath.Join(sub, name)
		if err := fetchToFile(ctx, mdl, b, t.key, dst); err != nil {
			return fmt.Errorf("fetching %s: %w", t.key, err)
		}
		v.Targets[i]["local"] = dst
	}
	return nil
}

// fetchToFile streams an object into a new file at dst.
func fetchToFile(ctx context.Context, mdl *model.Model, b *model.Object, key, dst string) error {
	body, _, err := mdl.OpenObject(ctx, b, key)
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, ctxReader{ctx, body}); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ctxReader makes a copy answer a cancel between reads.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// commandTemps are the temporary directories local copies were fetched into.
// They outlive the command — a background opener returns before the program
// it started has read the file — and are removed when the app quits.
var commandTemps struct {
	mu   sync.Mutex
	dirs []string
}

func (c *Controller) rememberCommandTemp(dir string) {
	commandTemps.mu.Lock()
	commandTemps.dirs = append(commandTemps.dirs, dir)
	commandTemps.mu.Unlock()
}

// removeCommandTemps deletes the local copies. Called on quit.
func removeCommandTemps() {
	commandTemps.mu.Lock()
	defer commandTemps.mu.Unlock()
	for _, d := range commandTemps.dirs {
		os.RemoveAll(d)
	}
	commandTemps.dirs = nil
}

// launchCommand runs a fully resolved command in its mode. UI goroutine.
func (c *Controller) launchCommand(cmd usercmd.Command, v usercmd.Values, mdl *model.Model) {
	line, err := cmd.Expand(v)
	if err != nil {
		c.error(cmd.Name, err)
		return
	}
	env := commandEnv(cmd, v, mdl)
	c.logActivity("command: %s (%d target(s))", cmd.Name, len(v.Targets))
	shellName, args := usercmd.Shell(line)

	switch cmd.Mode {
	case usercmd.ModeBackground:
		x := exec.Command(shellName, args...)
		x.Env = env
		tail := &tailBuffer{max: commandTailMax}
		x.Stdout, x.Stderr = tail, tail
		if err := x.Start(); err != nil {
			c.error(cmd.Name, err)
			return
		}
		c.queue.SetNotice(" started: " + tview.Escape(cmd.Name) + " ")
		go func() {
			if err := x.Wait(); err != nil {
				c.error(cmd.Name, commandFailure(err, tail.String()))
			}
		}()

	case usercmd.ModeOutput:
		wait, _, ctx, cancel := c.cancellableWait("Running " + cmd.Name + "...")
		go func() {
			x := exec.CommandContext(ctx, shellName, args...)
			x.Env = env
			out := &tailBuffer{max: commandOutputMax, head: true}
			x.Stdout, x.Stderr = out, out
			runErr := x.Run()
			finishWait(ctx, cancel, c.shell.Do, func(canceled bool) {
				wait.Close()
				if canceled {
					return
				}
				text := sanitizeText(out.Bytes())
				if out.cut {
					text += fmt.Sprintf("\n… output cut at %d bytes", commandOutputMax)
				}
				if runErr != nil {
					text += "\n" + commandFailure(runErr, "").Error()
				}
				if strings.TrimSpace(text) == "" {
					text = "(no output)"
				}
				c.showPlan(" "+tview.Escape(cmd.Name)+" ", text, nil, false)
			})
		}()

	default: // terminal
		// Off the UI goroutine, as the editor is: Suspend blocks until the
		// command (and the Enter after it) is done.
		go func() {
			var runErr error
			suspended := c.view.App.Suspend(func() {
				x := exec.Command(shellName, args...)
				x.Env = env
				x.Stdin, x.Stdout, x.Stderr = os.Stdin, os.Stdout, os.Stderr
				runErr = x.Run()
				if cmd.Waits() {
					status := "done"
					if runErr != nil {
						status = runErr.Error()
					}
					fmt.Fprintf(os.Stdout, "\n[%s: %s] Press Enter to return to s3duck-tui...", cmd.Name, status)
					_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
				}
			})
			c.shell.Do(func() {})
			switch {
			case !suspended:
				c.error(cmd.Name, fmt.Errorf("could not hand the terminal over"))
			case runErr != nil && !cmd.Waits():
				c.error(cmd.Name, commandFailure(runErr, ""))
			}
		}()
	}
}

// commandFailure words a failed run, with the end of its output.
func commandFailure(err error, tail string) error {
	var exit *exec.ExitError
	msg := err.Error()
	if errors.As(err, &exit) {
		msg = fmt.Sprintf("exited with status %d", exit.ExitCode())
	}
	if tail = strings.TrimSpace(tail); tail != "" {
		return fmt.Errorf("%s:\n%s", msg, tail)
	}
	return errors.New(msg)
}

// tailBuffer keeps at most max bytes of what is written to it: the last ones
// (for a failure report), or with head set the first ones (for output shown
// in full). Safe for the two writers exec gives it.
type tailBuffer struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	max  int
	head bool
	cut  bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.head {
		room := t.max - t.buf.Len()
		if room < len(p) {
			t.cut = true
			if room > 0 {
				t.buf.Write(p[:room])
			}
			return len(p), nil
		}
		t.buf.Write(p)
		return len(p), nil
	}
	t.buf.Write(p)
	if over := t.buf.Len() - t.max; over > 0 {
		t.cut = true
		t.buf.Next(over)
	}
	return len(p), nil
}

func (t *tailBuffer) Bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), t.buf.Bytes()...)
}

func (t *tailBuffer) String() string { return string(t.Bytes()) }

// ShowCommands lists the user's commands with their keys; Enter runs the
// highlighted one on the current targets.
func (c *Controller) ShowCommands() {
	if len(c.commands) == 0 {
		c.error("Commands", fmt.Errorf("no commands yet: add them to %s.\n\nExample:\n%s",
			usercmd.Path(c.params.HomeDir), commandsExample))
		return
	}
	var lay *shell.Layer
	list := tview.NewList()
	list.SetSelectedBackgroundColor(tcell.ColorBlue)
	list.SetSelectedTextColor(tcell.ColorWhite)
	list.SetBorder(true).SetTitle(" Commands — Enter: run · Esc: close ")
	for i, cmd := range c.commands {
		keys := c.commandKeys(i)
		mode := string(cmd.Mode)
		if mode == "" {
			mode = string(usercmd.ModeTerminal)
		}
		second := tview.Escape(cmd.Run)
		list.AddItem(tview.Escape(cmd.Name)+"  [gray]"+tview.Escape(keys)+" · "+mode+"[-]", second, 0, nil)
	}
	list.SetSelectedFunc(func(i int, _, _ string, _ rune) {
		lay.Close()
		c.RunCommand(i)
	})
	list.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyEsc {
			lay.Close()
			return nil
		}
		return ev
	})
	lay = c.pushModalClamped(list, 90, 2*len(c.commands)+2)
}

// commandKeys names the keys command i is bound to, for the picker.
func (c *Controller) commandKeys(i int) string {
	var keys []string
	id := commandAction(i)
	for _, h := range c.keys.help {
		if strings.HasPrefix(h.slot, "d:") && c.keys.direct[strings.TrimPrefix(h.slot, "d:")] == id {
			keys = append(keys, h.Chord)
		}
		if strings.HasPrefix(h.slot, "l:") && c.keys.leader[strings.TrimPrefix(h.slot, "l:")] == id {
			keys = append(keys, h.Chord)
		}
	}
	if len(keys) == 0 {
		return "no key"
	}
	return strings.Join(keys, ", ")
}

// commandsExample is the snippet the empty picker offers.
const commandsExample = `{"commands": [
  {"name": "Open", "run": "xdg-open {local}", "mode": "background", "key": "O"},
  {"name": "Head with DuckDB", "mode": "output", "credentials": true,
   "run": "duckdb -c \"select * from '$S3DUCK_URI' limit 20\""}
]}`
