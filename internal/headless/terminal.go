package headless

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// Object keys are arbitrary bytes, and a key can hold an escape sequence: a
// listing printed straight to a terminal would let the bucket's contents
// recolour, retitle or rewrite the user's screen. Names headed for a
// terminal are therefore shown with control characters escaped, the way GNU
// ls quotes them. Output to a pipe or a file is left byte-exact — a script
// reading `ls -r` wants the real key — and so is --json, whose encoding
// already escapes them.

// isTerminal reports whether w is a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// escapeControls renders C0 and C1 control characters and DEL as \xNN (\n
// and \t by name), leaving everything printable — non-ASCII included — as is.
func escapeControls(s string) string { return escape(s, false) }

// escapeLines is escapeControls for multi-line text (a sync plan, a
// message): its own line breaks stay line breaks; every other control
// character — the escape sequences are what matter — is escaped.
func escapeLines(s string) string { return escape(s, true) }

func escape(s string, keepNewlines bool) string {
	if !strings.ContainsFunc(s, isControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' && keepNewlines:
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case isControl(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isControl(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0)
}

// outText is what a name printed to stdout looks like: escaped on a
// terminal, exact otherwise.
func (r *runner) outText(s string) string {
	if r.ttyOut {
		return escapeControls(s)
	}
	return s
}

// safeArgs applies outText to the string arguments of a text line.
func (r *runner) safeArgs(a []any) []any {
	if !r.ttyOut {
		return a
	}
	out := make([]any, len(a))
	for i, v := range a {
		if s, ok := v.(string); ok {
			v = escapeControls(s)
		}
		out[i] = v
	}
	return out
}

// outLines is outText for multi-line output.
func (r *runner) outLines(s string) string {
	if r.ttyOut {
		return escapeLines(s)
	}
	return s
}
