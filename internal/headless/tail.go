package headless

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/cli"
	"github.com/nexusriot/s3duck-tui/internal/match"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/pager"
)

// setTail records cat's --tail and --interval.
func (o *opts) setTail(name, v string) error {
	if name == "interval" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 100*time.Millisecond {
			return usagef("--interval %q: want a duration such as 2s, 100ms or more", v)
		}
		o.interval = d
		return nil
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
		o.tail, o.tailBytes = &n, false
		return nil
	}
	n, err := match.ParseSize(v)
	if err != nil {
		return usagef("--tail %q: want a number of lines, or a size such as 64k", v)
	}
	o.tail, o.tailBytes = &n, true
	return nil
}

// tail is cat with --tail or --follow.
func (r *runner) tail(ctx context.Context, bucket *model.Object, u cli.S3URI) error {
	if pager.Compressed(u.Key) {
		return usagef("%s is compressed, so its end cannot be read on its own; pipe the whole object through a decompressor", u)
	}
	src := pager.Object{Model: r.mdl, Bucket: bucket, Key: u.Key}
	etag, size, err := src.Stat(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", u, err)
	}
	pg := pager.New(src, etag, size)
	var from int64
	if n := r.o.tail; n != nil {
		if r.o.tailBytes {
			from = max(0, size-*n)
		} else if from, err = pg.LineStart(ctx, int(min(*n, 1<<31-1))); err != nil {
			return fmt.Errorf("%s: %w", u, err)
		}
	}

	// The part that is there now, all of one version.
	const piece = 4 << 20
	var last []byte
	for off := from; off < size; {
		// Looking for the first line has read the end already.
		data := pg.Buffered(off)
		if data == nil {
			got, err := src.Range(ctx, off, min(piece, size-off), etag)
			if err != nil {
				return fmt.Errorf("%s: %w", u, err)
			}
			data = got.Data
		}
		if len(data) == 0 {
			break
		}
		if _, err := r.env.Stdout.Write(data); err != nil {
			return err
		}
		off += int64(len(data))
		if len(data) < pager.OverlapBytes {
			data = append(bytes.Clone(last), data...) // enough to recognise the object by
		}
		last = data
	}
	if !r.o.follow {
		return nil
	}

	f := pager.Follow(src, etag, size, last)
	failing := ""
	for {
		up, err := f.Poll(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A failed look is reported once and tried again: a follower is left
		// running, and the object may be back a moment later.
		if err != nil {
			if msg := explain(err); msg != failing {
				failing = msg
				r.note("%s: %s; still trying", u, msg)
			}
		} else {
			if failing != "" {
				failing = ""
				r.note("%s: back", u)
			}
			if up.Restarted {
				r.note("%s: replaced by a different object; following the new one", u)
			}
			if _, err := r.env.Stdout.Write(up.Data); err != nil {
				return err
			}
			if up.More {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.o.interval):
		}
	}
}
