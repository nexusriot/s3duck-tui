package buildinfo

import (
	"strings"
	"testing"
)

func TestSummary(t *testing.T) {
	defer func() { Commit, Epoch = "", "" }()
	if got := Summary(); !strings.HasPrefix(got, "development build, go") {
		t.Errorf("unstamped: %q", got)
	}
	Commit, Epoch = "abc123", "1767225600"
	if got := Summary(); !strings.HasPrefix(got, "commit abc123, source date 2026-01-01, go") {
		t.Errorf("stamped: %q", got)
	}
}
