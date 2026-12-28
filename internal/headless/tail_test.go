package headless

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCatTail(t *testing.T) {
	f := newFakeS3(t, "data")
	f.put("data", "app.log", "one\ntwo\nthree\nfour\n")
	f.put("data", "empty", "")
	f.put("data", "old.log.gz", "x")
	conf := writeConfig(t, prof("only", f.srv.URL))
	for args, want := range map[string]string{
		"--tail 2 s3://data/app.log":     "three\nfour\n",
		"--tail=99 s3://data/app.log":    "one\ntwo\nthree\nfour\n",
		"--tail 0 s3://data/app.log":     "",
		"--tail 0.01k s3://data/app.log": "hree\nfour\n",
		"--tail 5 s3://data/empty":       "",
	} {
		res := run(t, "cat", append([]string{"-c", conf}, strings.Fields(args)...)...)
		if res.code != 0 || res.stdout != want {
			t.Errorf("cat %s: %+v, want %q", args, res, want)
		}
	}
	if res := run(t, "cat", "-c", conf, "--tail", "1", "s3://data/old.log.gz"); res.code != exitUsage || !strings.Contains(res.stderr, "compressed") {
		t.Errorf("a compressed object: %+v", res)
	}
	if res := run(t, "cat", "-c", conf, "--tail", "1", "s3://data/none"); res.code != exitFail || !strings.Contains(res.stderr, "no such object") {
		t.Errorf("a missing object: %+v", res)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestCatFollow(t *testing.T) {
	f := newFakeS3(t, "data")
	f.put("data", "app.log", "one\ntwo\n")
	conf := writeConfig(t, prof("only", f.srv.URL))
	t.Setenv("HOME", t.TempDir())
	o, err := parse("cat", []string{"-c", conf, "-f", "--tail", "1", "--interval", "100ms", "s3://data/app.log"})
	if err != nil {
		t.Fatal(err)
	}
	var out, errs syncBuffer
	r := &runner{cmd: "cat", o: o, env: Env{Stdout: &out, Stderr: &errs, Getenv: os.Getenv}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.run(ctx) }()
	wait := func(b *syncBuffer, want string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !strings.HasSuffix(strings.TrimRight(b.String(), "\n"), want); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("got %q, want it to end with %q", b.String(), want)
			}
		}
	}
	wait(&out, "two")
	f.put("data", "app.log", "one\ntwo\nthree\n")
	wait(&out, "three")
	f.mu.Lock()
	delete(f.buckets["data"], "app.log")
	f.mu.Unlock()
	wait(&errs, "no such object; still trying")
	f.put("data", "app.log", "a new file\n")
	wait(&out, "a new file")
	wait(&errs, "following the new one")
	cancel()
	if err := <-done; err != context.Canceled {
		t.Errorf("stopped with %v", err)
	}
	if got := out.String(); got != "two\nthree\na new file\n" {
		t.Errorf("printed %q", got)
	}
}
