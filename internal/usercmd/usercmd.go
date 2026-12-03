// Package usercmd holds the user's own commands: external programs the
// browser can run on the highlighted or marked objects ("open with", "query
// with DuckDB", "aws s3 cp to somewhere else").
//
// A command is a shell line with placeholders. Placeholders are replaced by
// shell-quoted values, so a key with spaces, quotes or "$(…)" in it reaches
// the program as one argument and is never run as shell code. The same values
// are exported as S3DUCK_* environment variables, which is the safe way to
// use them inside a quoted string of your own ("select * from '$S3DUCK_URI'").
//
// This package is pure: it loads and validates commands.json and expands a
// template. Running them, which needs the terminal, is the controller's.
package usercmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// FileName is the commands file inside the config directory.
const FileName = "commands.json"

// Path is where the commands file lives.
func Path(homeDir string) string {
	return filepath.Join(homeDir, ".config", "s3duck-tui", FileName)
}

// Mode is how a command is run.
type Mode string

const (
	// ModeTerminal hands the terminal to the command (the TUI is suspended)
	// and, unless Wait is false, waits for Enter afterwards so its output can
	// be read. The default.
	ModeTerminal Mode = "terminal"
	// ModeBackground starts the command and returns at once; a failure is
	// reported with the tail of its output. For GUI openers (xdg-open, open).
	ModeBackground Mode = "background"
	// ModeOutput runs the command to completion behind a cancellable wait
	// and shows what it printed in a scrollable panel.
	ModeOutput Mode = "output"
)

// Command is one entry of commands.json.
type Command struct {
	// Name is what the picker, the palette and the hotkey panel call it.
	Name string `json:"name"`
	// Run is the shell line, with placeholders (see Placeholders).
	Run string `json:"run"`
	// Key binds the command to a browser key; LeaderKey to a key after the
	// leader. Either may be empty: every command is in the picker and the
	// palette anyway.
	Key       string `json:"key,omitempty"`
	LeaderKey string `json:"leader_key,omitempty"`
	// Mode is terminal (default), background or output.
	Mode Mode `json:"mode,omitempty"`
	// Wait, for a terminal command, pauses for Enter after it exits so its
	// output stays on screen. Default true.
	Wait *bool `json:"wait,omitempty"`
	// Credentials exports the profile's credentials to the command
	// (AWS_ACCESS_KEY_ID …, or AWS_PROFILE for a delegating profile, plus
	// AWS_ENDPOINT_URL and AWS_REGION), so aws, duckdb, rclone and friends can
	// reach the object themselves. Off unless asked for: a command line is
	// the last place a secret should leak to by accident.
	Credentials bool `json:"credentials,omitempty"`
}

// Waits reports whether a terminal command pauses after it exits.
func (c Command) Waits() bool { return c.Wait == nil || *c.Wait }

// file is commands.json.
type file struct {
	Commands []Command `json:"commands"`
}

// Placeholders are the names a template may use, each with what it stands
// for. The singular ones need exactly one target; the plural ones expand to
// every target, each quoted separately.
var Placeholders = map[string]string{
	"uri":      "s3://bucket/key of the target",
	"bucket":   "the target's bucket",
	"key":      "the target's key (a folder's ends in /)",
	"name":     "the target's base name",
	"url":      "a presigned GET URL for the target, valid for one hour",
	"local":    "a local copy of the target (downloaded to a temp file first; in a local pane, the file itself)",
	"prefix":   "the folder being shown",
	"profile":  "the open profile's name",
	"endpoint": "the profile's endpoint URL",
	"region":   "the profile's region",
	"uris":     "every target's s3:// URI",
	"keys":     "every target's key",
	"names":    "every target's base name",
	"urls":     "a presigned GET URL for every target",
	"locals":   "a local copy of every target",
}

// plural maps a list placeholder to the per-target value it repeats.
var plural = map[string]string{
	"uris": "uri", "keys": "key", "names": "name", "urls": "url", "locals": "local",
}

// perTarget are the placeholders whose value depends on the target.
var perTarget = map[string]bool{"uri": true, "bucket": true, "key": true, "name": true, "url": true, "local": true}

// envNames are the exported variables, by placeholder.
var envNames = map[string]string{
	"uri": "S3DUCK_URI", "bucket": "S3DUCK_BUCKET", "key": "S3DUCK_KEY", "name": "S3DUCK_NAME",
	"url": "S3DUCK_URL", "local": "S3DUCK_LOCAL", "prefix": "S3DUCK_PREFIX", "profile": "S3DUCK_PROFILE",
	"endpoint": "S3DUCK_ENDPOINT", "region": "S3DUCK_REGION",
	"uris": "S3DUCK_URIS", "keys": "S3DUCK_KEYS", "names": "S3DUCK_NAMES", "urls": "S3DUCK_URLS", "locals": "S3DUCK_LOCALS",
}

// Load reads the commands file. A missing file is no commands; anything
// wrong in it is a warning, and the commands that are usable are used — the
// keymap's rule.
func Load(path string) ([]Command, []string) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("%s: %v", path, err)}
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, []string{fmt.Sprintf("%s: %v (no commands loaded)", path, err)}
	}
	var out []Command
	var warnings []string
	seen := map[string]bool{}
	for i, c := range f.Commands {
		c.Name = strings.TrimSpace(c.Name)
		where := fmt.Sprintf("%s: command %d", FileName, i+1)
		if c.Name != "" {
			where = fmt.Sprintf("%s: %q", FileName, c.Name)
		}
		if err := c.Validate(); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v (skipped)", where, err))
			continue
		}
		if seen[c.Name] {
			warnings = append(warnings, fmt.Sprintf("%s: the name is used twice (skipped)", where))
			continue
		}
		seen[c.Name] = true
		out = append(out, c)
	}
	return out, warnings
}

// Validate checks a command on its own: a name, a line, a known mode and
// placeholders that exist.
func (c Command) Validate() error {
	if strings.TrimSpace(c.Name) == "" {
		return fmt.Errorf("no name")
	}
	if strings.TrimSpace(c.Run) == "" {
		return fmt.Errorf("no run line")
	}
	switch c.Mode {
	case "", ModeTerminal, ModeBackground, ModeOutput:
	default:
		return fmt.Errorf("unknown mode %q (terminal, background or output)", c.Mode)
	}
	for _, p := range scan(c.Run) {
		if p.name != "" && Placeholders[p.name] == "" {
			return fmt.Errorf("unknown placeholder {%s} (one of: %s)", p.name, strings.Join(names(), ", "))
		}
	}
	return nil
}

func names() []string {
	out := make([]string, 0, len(Placeholders))
	for n := range Placeholders {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// piece is a run of literal text or one placeholder.
type piece struct {
	text string
	name string
}

// scan splits a template into literal text and placeholders. "{name}" is a
// placeholder only when name is a lowercase word: "${HOME}" (a shell
// expansion, preceded by $) and "{a,b}" (brace expansion) are left as they
// are, and so are names this package does not know — Validate reports those.
func scan(tmpl string) []piece {
	var out []piece
	var lit strings.Builder
	for i := 0; i < len(tmpl); i++ {
		if tmpl[i] == '{' && (i == 0 || tmpl[i-1] != '$') {
			if j := strings.IndexByte(tmpl[i:], '}'); j > 1 {
				word := tmpl[i+1 : i+j]
				if isWord(word) {
					if lit.Len() > 0 {
						out = append(out, piece{text: lit.String()})
						lit.Reset()
					}
					out = append(out, piece{name: word})
					i += j
					continue
				}
			}
		}
		lit.WriteByte(tmpl[i])
	}
	if lit.Len() > 0 {
		out = append(out, piece{text: lit.String()})
	}
	return out
}

func isWord(s string) bool {
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return s != ""
}

// Uses reports whether the command needs the value of placeholder name,
// either as {name}, as its plural (or singular) form, or through its
// environment variable. It decides what is worth computing: a presigned URL
// or a local copy is made only for a command that reads it.
func (c Command) Uses(name string) bool {
	for _, p := range scan(c.Run) {
		if p.name == name || plural[p.name] == name {
			return true
		}
	}
	if env := envNames[name]; env != "" && strings.Contains(c.Run, env) {
		return true
	}
	for pl, sing := range plural {
		if sing == name && strings.Contains(c.Run, envNames[pl]) {
			return true
		}
	}
	return false
}

// Target is one object a command runs on.
type Target map[string]string

// Values are everything a template can name: the per-target values of each
// target, and the values every target shares.
type Values struct {
	Targets []Target
	Shared  map[string]string
}

// Expand replaces the placeholders in the command's line with quoted values.
// A singular per-target placeholder needs exactly one target.
func (c Command) Expand(v Values) (string, error) {
	var b strings.Builder
	for _, p := range scan(c.Run) {
		if p.name == "" {
			b.WriteString(p.text)
			continue
		}
		val, err := v.lookup(p.name)
		if err != nil {
			return "", err
		}
		b.WriteString(val)
	}
	return b.String(), nil
}

func (v Values) lookup(name string) (string, error) {
	if sing, ok := plural[name]; ok {
		if len(v.Targets) == 0 {
			return "", fmt.Errorf("{%s}: nothing is highlighted or marked", name)
		}
		parts := make([]string, 0, len(v.Targets))
		for _, t := range v.Targets {
			val, ok := t[sing]
			if !ok {
				return "", fmt.Errorf("{%s}: not available here", name)
			}
			parts = append(parts, Quote(val))
		}
		return strings.Join(parts, " "), nil
	}
	if perTarget[name] {
		switch len(v.Targets) {
		case 0:
			return "", fmt.Errorf("{%s}: nothing is highlighted", name)
		case 1:
		default:
			return "", fmt.Errorf("{%s} takes one object and %d are marked; use {%ss} for all of them", name, len(v.Targets), name)
		}
		val, ok := v.Targets[0][name]
		if !ok {
			return "", fmt.Errorf("{%s}: not available here", name)
		}
		return Quote(val), nil
	}
	val, ok := v.Shared[name]
	if !ok {
		return "", fmt.Errorf("{%s}: not available here", name)
	}
	return Quote(val), nil
}

// Env is the S3DUCK_* environment for the values: the singular variables
// describe the first target, the plural ones list every target one per line.
func (v Values) Env() []string {
	var out []string
	for name, val := range v.Shared {
		if env := envNames[name]; env != "" {
			out = append(out, env+"="+val)
		}
	}
	if len(v.Targets) > 0 {
		for name, val := range v.Targets[0] {
			if env := envNames[name]; env != "" {
				out = append(out, env+"="+val)
			}
		}
	}
	for pl, sing := range plural {
		var vals []string
		for _, t := range v.Targets {
			if val, ok := t[sing]; ok {
				vals = append(vals, val)
			}
		}
		if len(vals) > 0 {
			out = append(out, envNames[pl]+"="+strings.Join(vals, "\n"))
		}
	}
	sort.Strings(out)
	return out
}

// Quote makes s one shell word: single quotes for sh, double quotes for
// cmd.exe.
func Quote(s string) string {
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Shell is the interpreter a command line runs under.
func Shell(line string) (name string, args []string) {
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/C", line}
	}
	return "/bin/sh", []string{"-c", line}
}
