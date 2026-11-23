// Package headless is the command-line half of the app: a handful of
// subcommands (ls, cat, cp, rm, presign) that run against a stored profile
// without starting the TUI, so a script or a cron job can use the same
// profiles, credentials (SSO, assume-role, static keys), throttle, read-only
// and safe-delete settings as the browser.
//
// Every command resolves the profile through internal/profile, the same code
// the TUI uses, and talks to S3 through the model; nothing here is a second
// implementation of a transfer.
package headless

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/cli"
	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/profile"
)

// Commands are the subcommand names, in the order the help lists them.
var Commands = []string{"ls", "cat", "cp", "rm", "presign"}

// IsCommand reports whether word names a subcommand. A subcommand is always
// the first argument; a location argument for the TUI is an s3:// URI, so the
// two cannot be confused.
func IsCommand(word string) bool {
	for _, c := range Commands {
		if c == word {
			return true
		}
	}
	return false
}

// Env is what a command reads and writes; tests substitute their own.
type Env struct {
	Stdout, Stderr io.Writer
	// Stdin is the body of "cp - s3://…"; nil reads nothing.
	Stdin  io.Reader
	Getenv func(string) string
	// Open builds the client for a profile. nil means profile.Open; tests
	// point it at a fake endpoint.
	Open func(*cfg.Config) (*model.Model, error)
}

// StdEnv is the process's own streams.
func StdEnv() Env {
	return Env{Stdout: os.Stdout, Stderr: os.Stderr, Stdin: os.Stdin, Getenv: os.Getenv}
}

// Exit statuses: 2 for a command-line mistake, as the TUI's own flags use.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
	// exitInterrupted is the shell's own status for a command stopped by
	// Ctrl-C (128 + SIGINT), so a calling script sees what happened.
	exitInterrupted = 130
)

// opts is a parsed subcommand line.
type opts struct {
	profile, config string
	recursive       bool
	noClobber       bool
	quiet           bool
	put, qr         bool
	permanent       bool
	expires         time.Duration
	help            bool
	args            []string
}

// flagSpec says which flags a command takes; the common ones (profile,
// config, quiet, help) every command does.
type flagSpec struct {
	recursive, noClobber, put, qr, expires, permanent bool
}

var specs = map[string]flagSpec{
	"ls":      {recursive: true},
	"cat":     {},
	"cp":      {recursive: true, noClobber: true},
	"rm":      {recursive: true, permanent: true},
	"presign": {put: true, qr: true, expires: true},
}

type usageErr struct{ msg string }

func (e usageErr) Error() string { return e.msg }

func usagef(format string, a ...any) error { return usageErr{fmt.Sprintf(format, a...)} }

// parseExpiry reads --expires: a Go duration ("90m", "12h") or whole days
// ("7d"), the unit people actually think in for share links.
func parseExpiry(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if d, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(d, "%d", &n); err != nil || n <= 0 || fmt.Sprint(n) != d {
			return 0, fmt.Errorf("--expires %q: want a duration such as 15m, 12h or 7d", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	v, err := time.ParseDuration(s)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("--expires %q: want a duration such as 15m, 12h or 7d", s)
	}
	return v, nil
}

// parse reads a subcommand's arguments. Flags may come before or after the
// operands, as for the TUI's own flags; "--" ends them.
func parse(cmd string, args []string) (opts, error) {
	spec := specs[cmd]
	o := opts{expires: time.Hour}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			o.args = append(o.args, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			o.args = append(o.args, a)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		takeValue := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", usagef("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		flag := func(allowed bool, set *bool) error {
			if !allowed {
				return usagef("%s does not take %s", cmd, a)
			}
			if hasValue {
				return usagef("%s takes no value", a)
			}
			*set = true
			return nil
		}
		var err error
		switch name {
		case "p", "profile":
			o.profile, err = takeValue()
		case "c", "config":
			o.config, err = takeValue()
		case "q", "quiet":
			err = flag(true, &o.quiet)
		case "h", "help":
			err = flag(true, &o.help)
		case "r", "recursive":
			err = flag(spec.recursive, &o.recursive)
		case "n", "no-clobber":
			err = flag(spec.noClobber, &o.noClobber)
		case "put":
			err = flag(spec.put, &o.put)
		case "qr":
			err = flag(spec.qr, &o.qr)
		case "permanent":
			err = flag(spec.permanent, &o.permanent)
		case "e", "expires":
			if !spec.expires {
				return o, usagef("%s does not take %s", cmd, a)
			}
			var v string
			if v, err = takeValue(); err == nil {
				o.expires, err = parseExpiry(v)
				if err != nil {
					err = usageErr{err.Error()}
				}
			}
		default:
			return o, usagef("unknown flag %s", a)
		}
		if err != nil {
			return o, err
		}
	}
	return o, nil
}

// Run executes one subcommand and returns the exit status.
func Run(prog, cmd string, args []string, env Env) int {
	o, err := parse(cmd, args)
	if err != nil {
		fmt.Fprintf(env.Stderr, "%s %s: %v\n\n%s", prog, cmd, err, CommandUsage(prog, cmd))
		return exitUsage
	}
	if o.help {
		fmt.Fprint(env.Stdout, CommandUsage(prog, cmd))
		return exitOK
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	r := &runner{prog: prog, cmd: cmd, o: o, env: env}
	if err := r.run(ctx); err != nil {
		// Ctrl-C surfaces as whatever call it cut short ("context
		// canceled", "upload canceled for …"); say what happened instead.
		if ctx.Err() != nil {
			fmt.Fprintf(env.Stderr, "%s %s: interrupted\n", prog, cmd)
			return exitInterrupted
		}
		var ue usageErr
		if errors.As(err, &ue) {
			fmt.Fprintf(env.Stderr, "%s %s: %v\n\n%s", prog, cmd, err, CommandUsage(prog, cmd))
			return exitUsage
		}
		fmt.Fprintf(env.Stderr, "%s %s: %s\n", prog, cmd, explain(err))
		return exitFail
	}
	return exitOK
}

// runner carries one command's state.
type runner struct {
	prog, cmd string
	o         opts
	env       Env
	prof      *cfg.Config
	mdl       *model.Model
	// region is the bucket the client was last pointed at, so a command
	// touching one bucket resolves its region once.
	region string
}

func (r *runner) run(ctx context.Context) error {
	if err := r.connect(); err != nil {
		return err
	}
	switch r.cmd {
	case "ls":
		return r.ls(ctx)
	case "cat":
		return r.cat(ctx)
	case "cp":
		return r.cp(ctx)
	case "rm":
		return r.rm(ctx)
	case "presign":
		return r.presign(ctx)
	}
	return usagef("unknown command %q", r.cmd)
}

// connect loads the profile file and builds the client.
func (r *runner) connect() error {
	if r.o.config != "" {
		// A missing default config is created on first run; a missing
		// --config is almost always a typo.
		if _, err := os.Stat(r.o.config); err != nil {
			return usagef("--config: %v", err)
		}
	}
	params := cfg.NewParams(r.o.config)
	if params.LoadErr != nil {
		return params.LoadErr
	}
	prof, err := profile.Resolve(params.Config, r.o.profile, true)
	if err != nil {
		return usageErr{err.Error()}
	}
	r.prof = prof
	open := r.env.Open
	if open == nil {
		open = profile.Open
	}
	mdl, err := open(prof)
	if err != nil {
		return fmt.Errorf("profile %q: %w", prof.Name, err)
	}
	r.mdl = mdl
	return nil
}

// enter points the client at bucket's region, as entering it in the browser
// does. A failure leaves the client as it was: some endpoints do not answer
// GetBucketLocation at all and serve every bucket from the one URL, and the
// request that follows reports any real problem better than this would.
func (r *runner) enter(bucket string) *model.Object {
	if r.region != bucket {
		_ = r.mdl.RefreshClient(&bucket)
		r.region = bucket
	}
	return model.BucketObject(bucket)
}

// refuseWrite applies the profile's read-only guard to a command that writes.
func (r *runner) refuseWrite(what string) error {
	if r.prof.ReadOnly {
		return fmt.Errorf("profile %q is read-only: refusing to %s", r.prof.Name, what)
	}
	return nil
}

// note prints a progress line to stderr unless --quiet. Results (listings,
// object bodies, links) go to stdout; progress never does, so a pipe gets
// only the data.
func (r *runner) note(format string, a ...any) {
	if !r.o.quiet {
		fmt.Fprintf(r.env.Stderr, format+"\n", a...)
	}
}

// parseURI reads an operand that must be an s3:// URI.
func parseURI(s string) (cli.S3URI, error) {
	u, err := cli.ParseS3URI(s)
	if err != nil {
		return u, usageErr{err.Error()}
	}
	return u, nil
}

// asFolder turns a prefix into a folder prefix ("logs" → "logs/"); the
// bucket root stays "".
func asFolder(prefix string) string {
	if prefix == "" || strings.HasSuffix(prefix, "/") {
		return prefix
	}
	return prefix + "/"
}

// Usage is the section the TUI's --help appends for the subcommands.
func Usage(prog string) string {
	return fmt.Sprintf(`Commands (run without the TUI; the command comes first):
  %[1]s ls [-r] [s3://bucket[/prefix]]     list buckets, a folder, or (-r) every key
  %[1]s cat s3://bucket/key                write an object to stdout
  %[1]s cp [-r] [-n] SRC DST               copy: local → s3, s3 → local, s3 → s3
  %[1]s rm [-r] s3://bucket/key            delete an object (or, -r, a folder)
  %[1]s presign [--expires 1h] [--put] [--qr] s3://bucket/key
                                           print a presigned GET (or PUT) link
  Each takes -p/--profile, -c/--config and -q/--quiet; '%[1]s CMD --help'
  says more.
`, prog)
}

// CommandUsage is one subcommand's --help.
func CommandUsage(prog, cmd string) string {
	common := `
  -p, --profile NAME   the profile to use (optional when only one is configured)
  -c, --config FILE    use FILE instead of ~/.config/s3duck-tui/config.json
  -q, --quiet          no progress lines on stderr
  -h, --help           print this help
`
	switch cmd {
	case "ls":
		return fmt.Sprintf(`Usage: %s ls [flags] [s3://bucket[/prefix]]

Without a location, lists the buckets. With one, lists that folder: folders
as "PRE name/", objects as date, size and name. A key that is an object
lists just that object.

  -r, --recursive      every key under the prefix, by full key
%s`, prog, common)
	case "cat":
		return fmt.Sprintf(`Usage: %s cat [flags] s3://bucket/key

Writes the object's bytes to stdout.
%s`, prog, common)
	case "cp":
		return fmt.Sprintf(`Usage: %s cp [flags] SRC DST

  local → s3     %[1]s cp report.pdf s3://bucket/docs/
  s3 → local     %[1]s cp s3://bucket/docs/report.pdf .
  s3 → s3        %[1]s cp s3://bucket/a.txt s3://other/b.txt   (server-side)
  stdin → s3     tar c dir | %[1]s cp - s3://bucket/dir.tar
  s3 → stdout    %[1]s cp s3://bucket/a.txt -

A destination ending in / (or an existing local directory) keeps the
source's name. Downloads land in a temporary file renamed into place only
when complete. Existing destinations are replaced unless -n is given.
Writes to S3 honour the profile's read-only flag, Content-Type detection,
encryption and checksum settings.

  -r, --recursive      copy a directory or a prefix, keeping the tree
  -n, --no-clobber     skip destinations that already exist
%s`, prog, common)
	case "rm":
		return fmt.Sprintf(`Usage: %s rm [flags] s3://bucket/key

Deletes one object, or with -r every object under a folder. The bucket root
is never emptied this way. On a safe-delete (trash) profile the command
refuses unless --permanent is given: the trash is the TUI's, and a script
that believed it was recoverable would be wrong.

  -r, --recursive      delete everything under the folder
      --permanent      delete for good on a safe-delete profile
%s`, prog, common)
	case "presign":
		return fmt.Sprintf(`Usage: %s presign [flags] s3://bucket/key

Prints a presigned link. An anonymous profile prints the plain public URL.

  -e, --expires DUR    how long the link works: 15m, 1h, 24h, 7d (default 1h,
                       at most 7d)
      --put            an upload (PUT) link instead of a download link:
                       curl -T FILE '<link>'
      --qr             also draw the link as a QR code, for a phone
%s`, prog, common)
	}
	return Usage(prog)
}
