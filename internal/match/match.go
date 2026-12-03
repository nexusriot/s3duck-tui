// Package match is the query syntax shared by the browser's filter, the
// recursive search, sync's exclude list and the headless find command.
package match

import (
	"fmt"
	"regexp"
	"strings"
)

// Query syntax shared by the in-listing filter, the recursive search and the
// sync exclude list. The mode comes from the query itself, so there is no
// toggle to discover:
//
//	report        substring, case-insensitive
//	*.log         glob, anchored (a full match), case-insensitive
//	re:^2024-\d+  regular expression, case-insensitive unless (?-i) is given
//
// The glob dialect is two metacharacters wide: "*" (any run, including "/")
// and "?" (exactly one character). "*" crossing path separators is the point —
// the search matches full keys, so "*.log" must find "logs/2024/app.log".
// Character classes are left to "re:" rather than half-implemented here.
const RegexPrefix = "re:"

// Kind is how a query is read.
type Kind int

const (
	Substring Kind = iota
	GlobKind
	Regex
	// None matches nothing. It is what an unparseable query degrades to,
	// so a half-typed regex in the live filter empties the listing (visibly,
	// with the reason in the title) instead of breaking the render.
	None
)

// Matcher is a compiled query. The zero value matches everything, which is
// what an empty filter must do.
type Matcher struct {
	Raw  string
	Kind Kind
	// lower is the case-folded query for substring/glob comparison.
	lower string
	re    *regexp.Regexp
}

// New compiles a query. It returns an error only for a malformed
// regular expression; every other input is a valid substring or glob.
func New(q string) (Matcher, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return Matcher{}, nil
	}
	if rest, ok := cutPrefixFold(q, RegexPrefix); ok {
		if rest == "" {
			return Matcher{Raw: q, Kind: None}, fmt.Errorf("empty regular expression")
		}
		// Case-insensitive by default, matching the other two modes. An
		// explicit (?-i) in the pattern still wins — the flag is a prefix, not
		// a wrapper, so the user keeps control.
		re, err := regexp.Compile("(?i)" + rest)
		if err != nil {
			return Matcher{Raw: q, Kind: None}, err
		}
		return Matcher{Raw: q, Kind: Regex, re: re}, nil
	}
	if strings.ContainsAny(q, "*?") {
		return Matcher{Raw: q, Kind: GlobKind, lower: strings.ToLower(q)}, nil
	}
	return Matcher{Raw: q, Kind: Substring, lower: strings.ToLower(q)}, nil
}

// Must compiles a query, degrading a broken one to "matches nothing".
// For the live filter, where every keystroke is a query and half of them are
// incomplete.
func Must(q string) Matcher {
	m, err := New(q)
	if err != nil {
		return Matcher{Raw: q, Kind: None}
	}
	return m
}

// cutPrefixFold is strings.CutPrefix with a case-insensitive prefix test.
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return s, false
	}
	return s[len(prefix):], true
}

// Empty reports whether this matcher accepts everything (no query).
func (m Matcher) Empty() bool { return m.Kind == Substring && m.lower == "" }

// Broken reports whether the query failed to compile.
func (m Matcher) Broken() bool { return m.Kind == None }

// Match tests one candidate string.
func (m Matcher) Match(s string) bool {
	switch m.Kind {
	case None:
		return false
	case Regex:
		return m.re.MatchString(s)
	case GlobKind:
		return Glob(m.lower, strings.ToLower(s))
	default:
		if m.lower == "" {
			return true
		}
		return strings.Contains(strings.ToLower(s), m.lower)
	}
}

// Glob reports whether s matches pattern in full. Both arguments are
// expected pre-folded by the caller.
//
// The algorithm is the classic two-cursor scan with one backtrack point rather
// than recursion: a pattern like "*a*b*c" over a long key would otherwise
// branch exponentially, and keys here come from listings that can hold a
// hundred thousand of them.
func Glob(pattern, s string) bool {
	p := []rune(pattern)
	str := []rune(s)
	var pi, si int
	star, backtrack := -1, 0
	for si < len(str) {
		switch {
		// "*" is tested first: a key holding a literal "*" at this position
		// must not consume the wildcard as a plain character, which made
		// "*" fail to match "*abc".
		case pi < len(p) && p[pi] == '*':
			star = pi
			pi++
			backtrack = si
		case pi < len(p) && (p[pi] == '?' || p[pi] == str[si]):
			pi++
			si++
		case star >= 0:
			// Mismatch, but an earlier "*" can absorb one more character.
			pi = star + 1
			backtrack++
			si = backtrack
		default:
			return false
		}
	}
	// Trailing "*"s in the pattern are free; anything else is unmatched.
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// Label names the mode for the UI, so a user who typed a glob can see
// that it was read as one.
func (m Matcher) Label() string {
	switch m.Kind {
	case Regex:
		return "regex"
	case GlobKind:
		return "glob"
	case None:
		return "bad pattern"
	default:
		return "text"
	}
}
