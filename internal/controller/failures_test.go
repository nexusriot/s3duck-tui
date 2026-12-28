package controller

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/ops"
)

func TestFailureFileName(t *testing.T) {
	when := time.Date(2026, 9, 2, 18, 15, 0, 0, time.UTC)
	if got := failureFileName("Copy to", when); got != "s3duck-copy-to-failures-20260902-181500.txt" {
		t.Errorf("failureFileName = %q", got)
	}
}

func TestWriteFailureReport(t *testing.T) {
	dir := t.TempDir()
	path, err := writeFailureReport("Sync", []ops.Failure{
		{Label: "one", Err: errors.New("first")}, {Label: "two", Err: errors.New("second")},
	}, dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "one\tfirst") || !strings.Contains(string(body), "two\tsecond") {
		t.Errorf("export = %q, want every failure, tab-separated", body)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0600 {
		t.Errorf("export mode = %v, want 0600 (it names object keys)", perm)
	}

	// Nothing to export is refused rather than writing an empty file the
	// user would then go looking through.
	if _, err := writeFailureReport("Sync", nil, dir, time.Now()); err == nil {
		t.Error("exporting an empty ledger should error")
	}
}

func TestHumanCount(t *testing.T) {
	cases := map[int]string{0: "0", 999: "999", 1000: "1 000", 127000: "127 000", 1234567: "1 234 567"}
	for in, want := range cases {
		if got := humanCount(in); got != want {
			t.Errorf("humanCount(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestPartialNote(t *testing.T) {
	if got := partialNote(false, 10); got != "" {
		t.Errorf("a complete listing needs no note, got %q", got)
	}
	// Capped: the note has to point at the way to find the rest.
	if got := partialNote(true, listCap); !strings.Contains(got, "Ctrl+F") {
		t.Errorf("capped note = %q", got)
	}
	// Cancelled: retrying is the way out.
	if got := partialNote(true, 12); !strings.Contains(got, "retry") {
		t.Errorf("cancelled note = %q", got)
	}
}

// The export goes to the download directory, which need not exist yet
// (~/Downloads is absent on many servers); it used to fail there.
func TestWriteFailureReportCreatesItsDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Downloads", "nested")
	path, err := writeFailureReport("Sync", []ops.Failure{{Label: "a.txt", Err: errors.New("boom")}}, dir, time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("writeFailureReport into a missing directory: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("report not written: %v", err)
	}
}
