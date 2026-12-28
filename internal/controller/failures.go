package controller

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/ops"
)

// failureFileName is the export's name. Time is passed in rather than read so
// the naming is testable.
func failureFileName(name string, now time.Time) string {
	slug := strings.ToLower(strings.ReplaceAll(name, " ", "-"))
	return fmt.Sprintf("s3duck-%s-failures-%s.txt", slug, now.Format("20060102-150405"))
}

// writeFailureReport writes an operation's whole failure list, one
// "label<TAB>error" a line, into dir and returns the path.
func writeFailureReport(name string, failures []ops.Failure, dir string, now time.Time) (string, error) {
	if len(failures) == 0 {
		return "", fmt.Errorf("nothing to export")
	}
	// The directory is the profile's download directory, which need not
	// exist yet (~/Downloads is absent on many servers).
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, f := range failures {
		fmt.Fprintf(&b, "%s\t%v\n", f.Label, f.Err)
	}
	path := filepath.Join(dir, failureFileName(name, now))
	if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
		return "", err
	}
	return path, nil
}
