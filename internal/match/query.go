package match

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
)

// Entry is what a Query is asked about. Zero fields mean "not known", and a
// condition on something not known does not match: a listing gives folders no
// size, date or storage class.
type Entry struct {
	Name  string
	Size  int64
	Mod   time.Time
	Class string
	IsDir bool
}

// Predicate is one condition on an entry's attributes.
type Predicate struct {
	// Text is the term it was written as.
	Text string
	Test func(e Entry, now time.Time) bool
}

// Query is a name pattern and any number of conditions, all of which have to
// hold. The zero value matches everything.
type Query struct {
	Raw   string
	Name  Matcher
	Preds []Predicate
	// Err is why the query cannot be read; such a query matches nothing.
	Err error
}

// predicates are the condition prefixes. A term starting with one is a
// condition; every other term belongs to the name pattern.
var predicates = map[string]func(arg string) (func(Entry, time.Time) bool, error){
	"size":  parseSizePred,
	"age":   parseAgePred,
	"mod":   parseModPred,
	"class": parseClassPred,
	"type":  parseTypePred,
}

// splitPredicate recognises "size:…" and friends.
func splitPredicate(term string) (name, arg string, ok bool) {
	name, arg, ok = strings.Cut(term, ":")
	name = strings.ToLower(name)
	return name, arg, ok && predicates[name] != nil
}

// FirstPredicate returns the first condition in q, or "". Callers that only
// have names to test use it to refuse one instead of misreading it.
func FirstPredicate(q string) string {
	for _, term := range strings.Fields(q) {
		if _, _, ok := splitPredicate(term); ok {
			return term
		}
	}
	return ""
}

// Parse reads a query: space-separated conditions (size:>100M, age:>90d,
// mod:2026-10, class:GLACIER, type:file) around the name pattern New reads. A
// query without a condition is a name pattern exactly as New takes it, spaces
// included. A broken query is returned with the error, and matches nothing.
func Parse(q string) (Query, error) {
	out := Query{Raw: strings.TrimSpace(q)}
	if FirstPredicate(q) == "" {
		out.Name, out.Err = New(q)
		return out, out.Err
	}
	var name []string
	for _, term := range strings.Fields(q) {
		kind, arg, ok := splitPredicate(term)
		if !ok {
			name = append(name, term)
			continue
		}
		test, err := predicates[kind](arg)
		if err != nil {
			out.Err = fmt.Errorf("%s: %w", term, err)
			return out, out.Err
		}
		out.Preds = append(out.Preds, Predicate{Text: term, Test: test})
	}
	out.Name, out.Err = New(strings.Join(name, " "))
	return out, out.Err
}

// Empty reports whether the query accepts everything.
func (q Query) Empty() bool { return q.Err == nil && len(q.Preds) == 0 && q.Name.Empty() }

// Broken reports whether the query could not be read.
func (q Query) Broken() bool { return q.Err != nil }

// Match tests one entry.
func (q Query) Match(e Entry, now time.Time) bool {
	return q.MatchAttrs(e, now) && q.Name.Match(e.Name)
}

// MatchAttrs tests the conditions alone, for a caller with its own idea of
// what the name pattern applies to.
func (q Query) MatchAttrs(e Entry, now time.Time) bool {
	if q.Err != nil {
		return false
	}
	for _, p := range q.Preds {
		if !p.Test(e, now) {
			return false
		}
	}
	return true
}

// Label says how the query was read: the name pattern's mode, the number of
// conditions, or what is wrong with it.
func (q Query) Label() string {
	if q.Err != nil {
		if q.Name.Broken() {
			return q.Name.Label()
		}
		return q.Err.Error()
	}
	if len(q.Preds) == 0 {
		return q.Name.Label()
	}
	conds := "1 condition"
	if len(q.Preds) > 1 {
		conds = fmt.Sprintf("%d conditions", len(q.Preds))
	}
	if q.Name.Empty() {
		return conds
	}
	return q.Name.Label() + ", " + conds
}

// SizeOver, SizeUnder, ModAfter and ModBefore are the conditions for callers
// that already hold the value. All four are strict.
func SizeOver(n int64) Predicate {
	return Predicate{Text: fmt.Sprintf("size:>%d", n), Test: sizeBetween(n+1, math.MaxInt64)}
}

func SizeUnder(n int64) Predicate {
	return Predicate{Text: fmt.Sprintf("size:<%d", n), Test: sizeBetween(0, n-1)}
}

func ModAfter(t time.Time) Predicate {
	return Predicate{Text: "mod:>" + t.Format(time.RFC3339), Test: func(e Entry, _ time.Time) bool {
		return !e.Mod.IsZero() && e.Mod.After(t)
	}}
}

func ModBefore(t time.Time) Predicate {
	return Predicate{Text: "mod:<" + t.Format(time.RFC3339), Test: func(e Entry, _ time.Time) bool {
		return !e.Mod.IsZero() && e.Mod.Before(t)
	}}
}

func sizeBetween(lo, hi int64) func(Entry, time.Time) bool {
	return func(e Entry, _ time.Time) bool { return !e.IsDir && e.Size >= lo && e.Size <= hi }
}

// comparison splits a condition's argument into its operator and operands:
// ">", ">=", "<", "<=", ".." (A..B) or "" (a bare value).
func comparison(arg string) (op, a, b string) {
	for _, op := range []string{">=", "<=", ">", "<"} {
		if rest, ok := strings.CutPrefix(arg, op); ok {
			return op, rest, ""
		}
	}
	if a, b, ok := strings.Cut(arg, ".."); ok {
		return "..", a, b
	}
	return "", arg, ""
}

func parseSizePred(arg string) (func(Entry, time.Time) bool, error) {
	op, as, bs := comparison(arg)
	a, err := ParseSize(as)
	if err != nil {
		return nil, err
	}
	switch op {
	case ">":
		return SizeOver(a).Test, nil
	case ">=":
		return sizeBetween(a, math.MaxInt64), nil
	case "<":
		return SizeUnder(a).Test, nil
	case "<=":
		return sizeBetween(0, a), nil
	case "..":
		b, err := ParseSize(bs)
		if err != nil {
			return nil, err
		}
		if b < a {
			return nil, fmt.Errorf("the range is backwards")
		}
		return sizeBetween(a, b), nil
	}
	return sizeBetween(a, a), nil
}

func parseAgePred(arg string) (func(Entry, time.Time) bool, error) {
	op, as, bs := comparison(arg)
	if op == "" {
		return nil, fmt.Errorf("want > or <, as in age:>90d")
	}
	a, err := parseAge(as)
	if err != nil {
		return nil, err
	}
	var hold func(age time.Duration) bool
	switch op {
	case ">":
		hold = func(d time.Duration) bool { return d > a }
	case ">=":
		hold = func(d time.Duration) bool { return d >= a }
	case "<":
		hold = func(d time.Duration) bool { return d < a }
	case "<=":
		hold = func(d time.Duration) bool { return d <= a }
	case "..":
		b, err := parseAge(bs)
		if err != nil {
			return nil, err
		}
		if b < a {
			return nil, fmt.Errorf("the range is backwards")
		}
		hold = func(d time.Duration) bool { return d >= a && d <= b }
	}
	return func(e Entry, now time.Time) bool { return !e.Mod.IsZero() && hold(now.Sub(e.Mod)) }, nil
}

// parseModPred reads dates as whole periods: "2026-10" is all of October, so
// ">" is after its last moment and ">=" from its first.
func parseModPred(arg string) (func(Entry, time.Time) bool, error) {
	op, as, bs := comparison(arg)
	from, to, err := parsePeriod(as)
	if err != nil {
		return nil, err
	}
	var hold func(t time.Time) bool
	switch op {
	case ">":
		hold = func(t time.Time) bool { return !t.Before(to) }
	case ">=":
		hold = func(t time.Time) bool { return !t.Before(from) }
	case "<":
		hold = func(t time.Time) bool { return t.Before(from) }
	case "<=":
		hold = func(t time.Time) bool { return t.Before(to) }
	default:
		if op == ".." {
			var start time.Time
			if start, to, err = parsePeriod(bs); err != nil {
				return nil, err
			}
			if start.Before(from) {
				return nil, fmt.Errorf("the range is backwards")
			}
		}
		hold = func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	}
	return func(e Entry, _ time.Time) bool { return !e.Mod.IsZero() && hold(e.Mod) }, nil
}

func parseClassPred(arg string) (func(Entry, time.Time) bool, error) {
	want, not := strings.CutPrefix(arg, "!")
	if want == "" {
		return nil, fmt.Errorf("want a storage class, as in class:GLACIER or class:!STANDARD")
	}
	return func(e Entry, _ time.Time) bool {
		class := e.Class
		if class == "" {
			class = "STANDARD" // what S3 means by leaving it out
		}
		return !e.IsDir && strings.EqualFold(class, want) != not
	}, nil
}

func parseTypePred(arg string) (func(Entry, time.Time) bool, error) {
	switch strings.ToLower(arg) {
	case "dir":
		return func(e Entry, _ time.Time) bool { return e.IsDir }, nil
	case "file":
		return func(e Entry, _ time.Time) bool { return !e.IsDir }, nil
	}
	return nil, fmt.Errorf("want type:dir or type:file")
}

// ParseSize reads a size: plain bytes, a one-letter binary suffix as find
// and du use it (10k, 100M, 2G, 1T — powers of 1024), or any unit
// go-humanize understands (1.5GiB, 100MB).
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	bad := fmt.Errorf("want bytes, or a size such as 10k, 100M, 2G or 1.5GiB")
	if s == "" {
		return 0, fmt.Errorf("empty size: %w", bad)
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
		return n, nil
	}
	mult := map[byte]float64{'k': 1 << 10, 'm': 1 << 20, 'g': 1 << 30, 't': 1 << 40}
	last := s[len(s)-1] | 0x20
	if m, ok := mult[last]; ok {
		if f, err := strconv.ParseFloat(s[:len(s)-1], 64); err == nil && f >= 0 && f*m < math.MaxInt64 {
			return int64(f * m), nil
		}
	}
	n, err := humanize.ParseBytes(s)
	if err != nil || n > math.MaxInt64 {
		return 0, bad
	}
	return int64(n), nil
}

// parseAge reads "12h", "90d", "6w" or "1y" (365 days).
func parseAge(s string) (time.Duration, error) {
	bad := fmt.Errorf("want an age such as 12h, 90d, 6w or 1y")
	if s == "" {
		return 0, bad
	}
	const day = 24 * time.Hour
	unit := map[byte]time.Duration{'h': time.Hour, 'd': day, 'w': 7 * day, 'y': 365 * day}[s[len(s)-1]|0x20]
	n, err := strconv.ParseFloat(s[:len(s)-1], 64)
	if unit == 0 || err != nil || n < 0 || n*float64(unit) >= math.MaxInt64 {
		return 0, bad
	}
	return time.Duration(n * float64(unit)), nil
}

// parsePeriod reads a day, a month or a year in local time, as [from, to).
func parsePeriod(s string) (from, to time.Time, err error) {
	for _, l := range []struct {
		layout  string
		y, m, d int
	}{{"2006-01-02", 0, 0, 1}, {"2006-01", 0, 1, 0}, {"2006", 1, 0, 0}} {
		if from, err = time.ParseInLocation(l.layout, s, time.Local); err == nil {
			return from, from.AddDate(l.y, l.m, l.d), nil
		}
	}
	return from, to, fmt.Errorf("want a date such as 2026-10-31, 2026-10 or 2026")
}
