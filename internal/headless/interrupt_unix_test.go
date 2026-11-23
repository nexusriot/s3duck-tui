//go:build unix

package headless

import (
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Ctrl-C reads as "interrupted" with the shell's status 130, not as the
// "context canceled" of whatever call it cut short with a plain failure.
func TestInterruptedCommandSaysSo(t *testing.T) {
	f := newFakeS3(t, "b")
	f.put("b", "k", "v")
	inFlight := make(chan struct{}, 1)
	release := make(chan struct{})
	f.hold = func(r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/k") {
			select {
			case inFlight <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
	}
	t.Cleanup(func() { close(release) })
	conf := writeConfig(t, prof("only", f.srv.URL))

	done := make(chan result, 1)
	go func() { done <- run(t, "cat", "-c", conf, "s3://b/k") }()
	select {
	case <-inFlight:
	case <-time.After(10 * time.Second):
		t.Fatal("the GET never arrived")
	}
	// Run's signal handler is registered by now: the request is in flight.
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.code != exitInterrupted || !strings.Contains(res.stderr, "interrupted") || strings.Contains(res.stderr, "context canceled") {
			t.Errorf("%+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the command did not stop on SIGINT")
	}
}
