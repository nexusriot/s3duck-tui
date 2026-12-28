package match

import (
	"strings"
	"testing"
	"time"
)

func TestQueryConditions(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	const M = 1 << 20
	at := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.Local) }
	file := func(size int64, mod time.Time, class string) Entry {
		return Entry{Name: "logs/app.log", Size: size, Mod: mod, Class: class}
	}
	old, recent := at(2026, 10, 15, 9), at(2026, 12, 1, 6)
	dir := Entry{Name: "logs/", IsDir: true}
	for _, c := range []struct {
		q    string
		e    Entry
		want bool
	}{
		{"size:>100M", file(100*M+1, old, ""), true},
		{"size:>100M", file(100*M, old, ""), false},
		{"size:>=100M", file(100*M, old, ""), true},
		{"size:<1k", file(1023, old, ""), true},
		{"size:<1k", file(1024, old, ""), false},
		{"size:<=1k", file(1024, old, ""), true},
		{"size:10M..1G", file(10*M, old, ""), true},
		{"size:10M..1G", file(1025*M, old, ""), false},
		{"size:0", file(0, old, ""), true},
		{"size:0", file(1, old, ""), false},
		{"size:<1k", dir, false},
		{"SIZE:>1", file(2, old, ""), true},

		{"age:>30d", file(1, old, ""), true},
		{"age:>30d", file(1, recent, ""), false},
		{"age:<12h", file(1, recent, ""), true},
		{"age:1w..1y", file(1, old, ""), true},
		{"age:<1y", dir, false},

		{"mod:2026-10", file(1, old, ""), true},
		{"mod:2026-10", file(1, at(2026, 11, 1, 0), ""), false},
		{"mod:2026", file(1, recent, ""), true},
		{"mod:>2026-10-15", file(1, old, ""), false}, // that day is not after itself
		{"mod:>=2026-10-15", file(1, old, ""), true},
		{"mod:<2026-10-15", file(1, old, ""), false},
		{"mod:<=2026-10-15", file(1, old, ""), true},
		{"mod:2026-09..2026-10", file(1, at(2026, 10, 31, 23), ""), true},
		{"mod:2026", dir, false},

		{"class:glacier", file(1, old, "GLACIER"), true},
		{"class:!STANDARD", file(1, old, "GLACIER"), true},
		{"class:STANDARD", file(1, old, ""), true},
		{"class:!STANDARD", dir, false},

		{"type:dir", dir, true},
		{"type:file", dir, false},
		{"type:file", file(1, old, ""), true},

		{"*.log size:>100M age:>30d", file(200*M, old, ""), true},
		{"age:>30d *.log", file(1, old, ""), true},
		{"*.txt size:>1", file(2, old, ""), false},
		{"re:^size:", Entry{Name: "size:big"}, true},
	} {
		q, err := Parse(c.q)
		if err != nil {
			t.Errorf("%q: %v", c.q, err)
			continue
		}
		if got := q.Match(c.e, now); got != c.want {
			t.Errorf("%q on %+v = %v, want %v", c.q, c.e, got, c.want)
		}
	}
}

// Without a condition a query is what it always was, spaces and all.
func TestQueryLeavesNamePatternsAlone(t *testing.T) {
	now := time.Now()
	for q, name := range map[string]string{
		"my  report": "MY  Report.txt", "a:b": "xa:b", "s3:x": "s3:x", "": "anything", "sizes": "sizes.txt",
	} {
		got, err := Parse(q)
		if err != nil || !got.Match(Entry{Name: name}, now) {
			t.Errorf("%q does not match %q (%v)", q, name, err)
		}
	}
	if q, _ := Parse("  "); !q.Empty() {
		t.Error("a blank query is not empty")
	}
	if q, _ := Parse("size:>1"); q.Empty() {
		t.Error("a query with a condition is empty")
	}
}

func TestBrokenQueriesMatchNothingAndSayWhy(t *testing.T) {
	for q, why := range map[string]string{
		"size:": "empty size", "size:>": "empty size", "size:>abc": "want bytes", "size:5G..1M": "backwards",
		"age:90d": "want > or <", "age:>": "want an age", "age:>5x": "want an age",
		"mod:yesterday": "want a date", "mod:>2026-13": "want a date", "mod:2026..2025": "backwards",
		"class:": "storage class", "class:!": "storage class", "type:link": "type:dir",
		"size:>1 re:[": "bad pattern",
	} {
		got, err := Parse(q)
		if err == nil || !got.Broken() || got.Empty() || got.Match(Entry{Name: q, Size: 5}, time.Now()) {
			t.Errorf("%q was accepted: %+v", q, got)
		}
		if !strings.Contains(got.Label(), why) {
			t.Errorf("%q: label %q does not mention %q", q, got.Label(), why)
		}
	}
}

func TestQueryLabel(t *testing.T) {
	for q, want := range map[string]string{
		"a": "text", "*.log": "glob", "size:>1": "1 condition", "*.log size:>1 age:>1d": "glob, 2 conditions",
	} {
		if got, _ := Parse(q); got.Label() != want {
			t.Errorf("%q: %q, want %q", q, got.Label(), want)
		}
	}
}

func TestParseSize(t *testing.T) {
	cases := map[string]int64{"0": 0, "123": 123, "10k": 10 << 10, "100M": 100 << 20, "2G": 2 << 30, "1.5GiB": 3 << 29, "100MB": 100e6}
	for in, want := range cases {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "x", "-5", "10q"} {
		if _, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) accepted", bad)
		}
	}
}
