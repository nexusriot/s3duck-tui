package usercmd

import (
	"reflect"
	"testing"
)

func TestSplit(t *testing.T) {
	for in, want := range map[string][]string{
		"":                          nil,
		"  pass  s3/prod ":          {"pass", "s3/prod"},
		`op read 'op://a b/$x'`:     {"op", "read", "op://a b/$x"},
		`x "a \"b\" \\ \n" c\ d ''`: {"x", `a "b" \ \n`, "c d", ""},
		`pre'fix'ed`:                {"prefixed"},
	} {
		got, err := Split(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Split(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{`a 'b`, `a "b`, `a \`} {
		if _, err := Split(bad); err == nil {
			t.Errorf("Split(%q) should fail", bad)
		}
	}
}
