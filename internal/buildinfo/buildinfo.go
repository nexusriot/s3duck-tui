// Package buildinfo carries what the release build stamps into the binary.
package buildinfo

import (
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Set with -ldflags -X (see packaging/build.mk). Empty in a plain `go build`.
var (
	Commit string
	// Epoch is the build's SOURCE_DATE_EPOCH: the commit's time, not the
	// clock's, so the same tree builds to the same bytes.
	Epoch string
)

// Summary is the line --version prints under the version.
func Summary() string {
	var parts []string
	if Commit != "" {
		parts = append(parts, "commit "+Commit)
	}
	if n, err := strconv.ParseInt(Epoch, 10, 64); err == nil && n > 0 {
		parts = append(parts, "source date "+time.Unix(n, 0).UTC().Format("2006-01-02"))
	}
	if len(parts) == 0 {
		parts = append(parts, "development build")
	}
	parts = append(parts, runtime.Version()+" "+runtime.GOOS+"/"+runtime.GOARCH)
	return strings.Join(parts, ", ")
}
