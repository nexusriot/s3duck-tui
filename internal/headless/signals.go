package headless

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// stopSignals are what ends a command early. Ctrl-C is only one of them: cron
// and systemd timeouts, `docker stop`, a CI cancel and `kill` send SIGTERM, and
// closing the terminal or dropping an ssh session sends SIGHUP. Left at their
// defaults those killed the process on the spot, so an upload in flight never
// aborted its multipart upload — its parts stayed on the server, billed, with
// nothing listing them — and a download left its temp file behind.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// stopContext cancels the returned context on the first stop signal. signalled
// reports the exit status the shell would show for it (128 + signal number),
// or 0 if none arrived.
func stopContext() (ctx context.Context, stop func(), signalled func() int) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, stopSignals...)
	got := make(chan int, 1)
	go func() {
		select {
		case s := <-ch:
			code := exitInterrupted
			if n, ok := s.(syscall.Signal); ok {
				code = 128 + int(n)
			}
			got <- code
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(ch); cancel() }, func() int {
		select {
		case c := <-got:
			return c
		default:
			return 0
		}
	}
}
