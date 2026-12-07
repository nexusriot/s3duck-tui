//go:build e2e

package e2e

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// SIGTERM (kill, systemd, docker stop) and SIGHUP (a closed terminal window, a
// dropped ssh session) end the app the way "Quit anyway" does: running
// transfers are cancelled and clean up after themselves, and the process exits
// with the shell's status for the signal. They used to kill it where it stood,
// so an upload in flight kept its multipart upload open on the server, billed,
// with nothing listing it.
func TestStopSignalsAbortRunningUploads(t *testing.T) {
	for _, tc := range []struct {
		sig    string
		status string // the pane's exit status: 128 + the signal number
	}{{"TERM", "143"}, {"HUP", "129"}} {
		t.Run(tc.sig, func(t *testing.T) {
			s := newStore(t)
			h := newHome(t)
			h.file("Downloads/up.bin", strings.Repeat("u", 12<<20))
			p := h.profile(s.name, "")
			p.MaxBytesPerSec = 1 << 20 // several seconds for 12 MiB
			h.writeProfiles(p)

			u := startTUIWith(t, h, noClipboard)
			u.openProfile(s.name, "")
			u.press("l")
			u.waitFor("[local]", "up.bin")
			u.press("/")
			u.typeText("up.bin")
			u.press("Enter")
			u.waitUntil("the filter to show up.bin", func(scr string) bool { return strings.Contains(scr, "up.bin") })
			u.press("C-y")
			u.waitFor("Background")
			u.press("Enter")
			u.waitUntil("the upload to have opened its multipart upload", func(string) bool {
				ups, err := s.m.ListMultipartUploads(s.bucket)
				return err == nil && len(ups) > 0
			})

			pid := strings.TrimSpace(u.tmux("display-message", "-p", "-t", "e2e", "#{pane_pid}"))
			if out, err := exec.Command("kill", "-"+tc.sig, pid).CombinedOutput(); err != nil {
				t.Fatalf("kill -%s %s: %v %s", tc.sig, pid, err, out)
			}

			var state string
			deadline := time.Now().Add(waitTimeout)
			for {
				state = strings.TrimSpace(u.tmux("display-message", "-p", "-t", "e2e", "#{pane_dead} #{pane_dead_status}#{?pane_dead_signal, signal #{pane_dead_signal},}"))
				if state == "1" {
					state = u.zombieState()
				}
				if strings.HasPrefix(state, "1 ") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the app did not exit after SIG%s (state %q)", tc.sig, state)
				}
				time.Sleep(80 * time.Millisecond)
			}
			if state != "1 "+tc.status {
				t.Errorf("exit state after SIG%s = %q, want a clean exit with status %s", tc.sig, state, tc.status)
			}
			if ups, err := s.m.ListMultipartUploads(s.bucket); err != nil || len(ups) != 0 {
				t.Errorf("multipart uploads left open after SIG%s: %v %v", tc.sig, ups, err)
			}
		})
	}
}
