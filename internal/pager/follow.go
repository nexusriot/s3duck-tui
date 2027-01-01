package pager

import (
	"bytes"
	"context"
	"errors"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

const (
	// OverlapBytes is how much already seen text is read again with each
	// piece of new text, to check that the object really grew.
	OverlapBytes = 256
	// followMax is how far behind a follower may fall before Skip applies.
	followMax = 1 << 20
	// restartBytes is how much of a replaced object is shown.
	restartBytes = 16 << 10
)

// Follower watches an object for growth. S3 objects are replaced, never
// appended to, so growth means a new version that is longer and still holds
// the last text seen, at the same place. Any other new version is a restart.
type Follower struct {
	src  Source
	etag string
	size int64
	// last is the text just before size.
	last []byte
	// Skip lets a far-behind follower jump ahead, for a reader that shows the
	// end of the object; without it every byte is delivered.
	Skip bool
	// ahead is the size of version etag while part of it is still unread: the
	// next Poll reads on without asking for it again.
	ahead int64
}

// Update is what one Poll found.
type Update struct {
	Data []byte
	// Restarted says Data does not continue what came before: the object was
	// replaced (or, with Skip, had grown too far), and Data is from its end.
	Restarted bool
	// More says there is more to read right away.
	More bool
}

// Follow starts after the first size bytes of version etag, the last of which
// are tail. A negative size starts at the object's end instead: the first Poll
// is then a restart.
func Follow(src Source, etag string, size int64, tail []byte) *Follower {
	f := &Follower{src: src, etag: etag, size: size}
	f.keep(tail)
	return f
}

func (f *Follower) keep(data []byte) {
	f.last = append(f.last, data...)
	if n := len(f.last) - OverlapBytes; n > 0 {
		f.last = bytes.Clone(f.last[n:])
	}
}

// Poll looks once. A missing object is an error like any other; the caller
// decides whether to keep polling.
func (f *Follower) Poll(ctx context.Context) (Update, error) {
	etag, size := f.etag, f.ahead
	f.ahead = 0
	if size == 0 {
		var err error
		if etag, size, err = f.src.Stat(ctx); err != nil {
			return Update{}, err
		}
	}
	if etag == f.etag && size == f.size {
		return Update{}, nil
	}
	if f.size < 0 || size <= f.size || f.Skip && size-f.size > followMax {
		return f.restart(ctx, etag, size)
	}
	overlap := int64(len(f.last))
	r, err := f.src.Range(ctx, f.size-overlap, overlap+chunkBytes, etag)
	if errors.Is(err, model.ErrObjectChanged) {
		return Update{}, nil // replaced again meanwhile; the next look sees it
	}
	if err != nil {
		return Update{}, err
	}
	if !bytes.HasPrefix(r.Data, f.last) {
		return f.restart(ctx, etag, size)
	}
	fresh := r.Data[overlap:]
	f.etag, f.size = etag, f.size+int64(len(fresh))
	f.keep(fresh)
	more := f.size < size && len(fresh) > 0
	if more {
		f.ahead = size
	}
	return Update{Data: fresh, More: more}, nil
}

func (f *Follower) restart(ctx context.Context, etag string, size int64) (Update, error) {
	from := max(0, size-restartBytes)
	var data []byte
	if size > 0 {
		r, err := f.src.Range(ctx, from, size-from, etag)
		if errors.Is(err, model.ErrObjectChanged) {
			return Update{}, nil
		}
		if err != nil {
			return Update{}, err
		}
		data = r.Data
	}
	f.etag, f.size, f.last = etag, from+int64(len(data)), nil
	f.keep(data)
	if from > 0 {
		if i := bytes.IndexByte(data, '\n'); i >= 0 && i+1 < len(data) {
			data = data[i+1:]
		} else {
			data = trimStart(data)
		}
	}
	return Update{Data: data, Restarted: true}, nil
}
