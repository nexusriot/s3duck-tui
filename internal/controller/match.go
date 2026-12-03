package controller

import "github.com/nexusriot/s3duck-tui/internal/match"

// The query syntax (text, *.glob, re:regex) lives in internal/match, shared
// with the headless find command; these are the controller's spellings of it.

type matchKind = match.Kind

const (
	matchSubstring = match.Substring
	matchGlob      = match.GlobKind
	matchRegex     = match.Regex
	matchNone      = match.None
)

// matcher is a compiled query.
type matcher struct {
	m    match.Matcher
	kind matchKind
}

func wrapMatcher(m match.Matcher) matcher { return matcher{m: m, kind: m.Kind} }

func newMatcher(q string) (matcher, error) {
	m, err := match.New(q)
	return wrapMatcher(m), err
}

func mustMatcher(q string) matcher { return wrapMatcher(match.Must(q)) }

func (m matcher) empty() bool          { return m.m.Empty() }
func (m matcher) broken() bool         { return m.m.Broken() }
func (m matcher) match(s string) bool  { return m.m.Match(s) }
func (m matcher) matchLabel() string   { return m.m.Label() }
func globMatch(pattern, s string) bool { return match.Glob(pattern, s) }
