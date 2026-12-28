package controller

import (
	"time"

	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/nexusriot/s3duck-tui/internal/match"
	"github.com/nexusriot/s3duck-tui/internal/model"
)

// The query syntax (text, *.glob, re:regex, size:>1G and the other conditions)
// lives in internal/match, shared
// with the headless find command; these are the controller's spellings of it.

type matchKind = match.Kind

const (
	matchSubstring = match.Substring
	matchGlob      = match.GlobKind
	matchRegex     = match.Regex
	matchNone      = match.None
)

// matcher is a compiled query. Ages count from when it was compiled.
type matcher struct {
	q    match.Query
	kind matchKind
	now  time.Time
}

func newMatcher(q string) (matcher, error) {
	parsed, err := match.Parse(q)
	return matcher{q: parsed, kind: parsed.Name.Kind, now: time.Now()}, err
}

// mustMatcher is newMatcher for the live filter: a query that cannot be read
// (yet) matches nothing.
func mustMatcher(q string) matcher {
	m, _ := newMatcher(q)
	return m
}

func (m matcher) empty() bool        { return m.q.Empty() }
func (m matcher) broken() bool       { return m.q.Broken() }
func (m matcher) matchLabel() string { return m.q.Label() }

// match tests a bare name; matchObject and matchListed also know the rest.
func (m matcher) match(s string) bool { return m.q.Match(match.Entry{Name: s}, m.now) }

// matchObject tests one row of a listing, by its displayed name.
func (m matcher) matchObject(o *model.Object) bool {
	e := match.Entry{Name: *o.Key, IsDir: o.Ot != model.File}
	if o.Size != nil {
		e.Size = *o.Size
	}
	if o.LastModified != nil {
		e.Mod = *o.LastModified
	}
	if o.StorageClass != nil {
		e.Class = *o.StorageClass
	}
	return m.q.Match(e, m.now)
}

// matchListed tests one object of a recursive listing, by its full key.
func (m matcher) matchListed(o s3t.Object) bool {
	return m.q.Match(listedEntry(o), m.now)
}

func listedEntry(o s3t.Object) match.Entry {
	e := match.Entry{Name: *o.Key, Class: string(o.StorageClass)}
	if o.Size != nil {
		e.Size = *o.Size
	}
	if o.LastModified != nil {
		e.Mod = *o.LastModified
	}
	return e
}

func globMatch(pattern, s string) bool { return match.Glob(pattern, s) }
