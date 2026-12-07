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

// A command stopped by SIGTERM (cron or systemd timeout, docker stop, a CI
// cancel) or SIGHUP (the terminal or ssh session went away) stops cleanly like
// Ctrl-C does, and says so with the shell's status for that signal. Unhandled,
// either killed the process outright, leaving an in-flight multipart upload's
// parts on the server.
func TestStopSignalsInterruptCleanly(t *testing.T) {
	for _, tc := range []struct {
		sig  syscall.Signal
		code int
	}{{syscall.SIGTERM, 143}, {syscall.SIGHUP, 129}, {syscall.SIGINT, 130}} {
		t.Run(tc.sig.String(), func(t *testing.T) {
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
			if err := syscall.Kill(os.Getpid(), tc.sig); err != nil {
				t.Fatal(err)
			}
			select {
			case res := <-done:
				if res.code != tc.code || !strings.Contains(res.stderr, "interrupted") {
					t.Errorf("%v: %+v, want status %d and \"interrupted\"", tc.sig, res, tc.code)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the command did not stop on %v", tc.sig)
			}
		})
	}
}
