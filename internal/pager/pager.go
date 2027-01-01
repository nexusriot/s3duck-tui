// Package pager reads an object a page at a time, in either direction, and
// follows one that grows. It knows nothing about the screen: the TUI's preview
// and the headless cat both sit on it.
package pager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// Source is the object being read.
type Source interface {
	// Range reads up to n bytes at off, of the version named by etag ("" for
	// the current one). Fewer than n means the end.
	Range(ctx context.Context, off, n int64, etag string) (model.ObjectRange, error)
	// Stat reports the current version and size.
	Stat(ctx context.Context) (etag string, size int64, err error)
}

// Object is a Source over an S3 object.
type Object struct {
	Model  *model.Model
	Bucket *model.Object
	Key    string
}

func (o Object) Range(ctx context.Context, off, n int64, etag string) (model.ObjectRange, error) {
	return o.Model.ReadRange(ctx, o.Bucket, o.Key, off, n, etag)
}

func (o Object) Stat(ctx context.Context) (string, int64, error) {
	meta, err := o.Model.HeadObject(ctx, o.Bucket, o.Key)
	if err != nil {
		return "", 0, err
	}
	return strings.Trim(meta.ETag, `"`), meta.Size, nil
}

// Compressed reports a key whose name says its bytes are a compressed stream,
// which can only be read from the start.
func Compressed(key string) bool {
	key = strings.ToLower(key)
	return slices.ContainsFunc([]string{".gz", ".tgz", ".gzip", ".zst", ".zstd", ".bz2", ".xz"},
		func(ext string) bool { return strings.HasSuffix(key, ext) })
}

const (
	// chunkBytes is how much one request fetches.
	chunkBytes = 256 << 10
	// cachedChunks is how many of them are kept: going back and forth over
	// the last few megabytes costs nothing.
	cachedChunks = 16
	// PageBytes is how much one page holds at most.
	PageBytes = 64 << 10
)

// Page is a stretch of the object, whole lines wherever it can be.
type Page struct {
	From, To    int64
	Data        []byte
	First, Last bool
	// Cut says a line longer than a page was split at one of its edges.
	Cut bool
}

// Pager pages through one version of an object.
type Pager struct {
	src  Source
	etag string
	// size is -1 until the end has been seen.
	size int64
	// Binary pages are cut at fixed offsets, not at line ends.
	Binary bool
	page   int64

	cache map[int64][]byte
	order []int64 // least recently used first
}

// New pages through the version of src called etag. size may be -1.
func New(src Source, etag string, size int64) *Pager {
	return &Pager{src: src, etag: etag, size: size, page: PageBytes, cache: map[int64][]byte{}}
}

// Size is the object's size, or -1 while it is not known.
func (p *Pager) Size() int64 { return p.size }

// chunk returns the chunk starting at off, a multiple of chunkBytes.
func (p *Pager) chunk(ctx context.Context, off int64) ([]byte, error) {
	if data, ok := p.cache[off]; ok {
		i := slices.Index(p.order, off)
		p.order = append(slices.Delete(p.order, i, i+1), off)
		return data, nil
	}
	r, err := p.src.Range(ctx, off, chunkBytes, p.etag)
	if err != nil {
		return nil, err
	}
	if p.etag == "" {
		p.etag = r.ETag
	}
	switch {
	case r.Size >= 0:
		p.size = r.Size
	case len(r.Data) > 0 && len(r.Data) < chunkBytes:
		p.size = off + int64(len(r.Data))
	case len(r.Data) == 0 && (p.size < 0 || p.size > off):
		p.size = off
	}
	if len(p.order) >= cachedChunks {
		delete(p.cache, p.order[0])
		p.order = p.order[1:]
	}
	p.cache[off] = r.Data
	p.order = append(p.order, off)
	return r.Data, nil
}

// read returns the bytes in [from, to), fewer at the end of the object.
func (p *Pager) read(ctx context.Context, from, to int64) ([]byte, error) {
	out := make([]byte, 0, to-from)
	for off := from; off < to; {
		base := off - off%chunkBytes
		data, err := p.chunk(ctx, base)
		if err != nil {
			return nil, err
		}
		if off-base >= int64(len(data)) {
			break
		}
		data = data[off-base:]
		if int64(len(data)) > to-off {
			data = data[:to-off]
		}
		out = append(out, data...)
		off += int64(len(data))
	}
	return out, nil
}

// Forward returns the page that starts at from.
func (p *Pager) Forward(ctx context.Context, from int64) (Page, error) {
	// One byte more than a page, to tell a full last page from a middle one.
	data, err := p.read(ctx, from, from+p.page+1)
	if err != nil {
		return Page{}, err
	}
	pg := Page{From: from, First: from == 0, Last: int64(len(data)) <= p.page}
	if !pg.Last {
		data = data[:p.page]
		if !p.Binary {
			if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
				data = data[:i+1]
			} else {
				data, pg.Cut = trimEnd(data), true
			}
		}
	}
	pg.Data, pg.To = data, from+int64(len(data))
	return pg, nil
}

// Backward returns the page that ends at to.
func (p *Pager) Backward(ctx context.Context, to int64) (Page, error) {
	from := max(0, to-p.page)
	data, err := p.read(ctx, from, to)
	if err != nil {
		return Page{}, err
	}
	pg := Page{Last: p.size >= 0 && to >= p.size}
	if from > 0 && !p.Binary {
		n := len(data)
		// Up to the first line that starts inside; the newline ending the
		// page does not start one.
		if i := bytes.IndexByte(data, '\n'); i >= 0 && i+1 < n {
			data = data[i+1:]
		} else {
			data, pg.Cut = trimStart(data), true
		}
		from += int64(n - len(data))
	}
	if !p.Binary && !pg.Last && !bytes.HasSuffix(data, []byte("\n")) {
		pg.Cut = true
	}
	pg.From, pg.To, pg.First, pg.Data = from, from+int64(len(data)), from == 0, data
	return pg, nil
}

// End returns the last page.
func (p *Pager) End(ctx context.Context) (Page, error) {
	if p.size < 0 {
		return Page{}, errors.New("the size is not known")
	}
	return p.Backward(ctx, p.size)
}

// LineStart returns the offset at which the last n lines begin. A final
// newline ends the last line rather than starting an empty one.
func (p *Pager) LineStart(ctx context.Context, n int) (int64, error) {
	if p.size < 0 {
		return 0, errors.New("the size is not known")
	}
	if n <= 0 {
		return p.size, nil
	}
	for end := p.size; end > 0; {
		from := (end - 1) / chunkBytes * chunkBytes
		data, err := p.read(ctx, from, end)
		if err != nil {
			return 0, err
		}
		if int64(len(data)) < end-from {
			return 0, io.ErrUnexpectedEOF
		}
		for i := len(data) - 1; i >= 0; i-- {
			if data[i] == '\n' && from+int64(i) != p.size-1 {
				if n--; n == 0 {
					return from + int64(i) + 1, nil
				}
			}
		}
		end = from
	}
	return 0, nil
}

// Buffered returns the bytes from off on that an earlier read left in the
// cache, up to the end of their chunk; nil when there are none.
func (p *Pager) Buffered(off int64) []byte {
	base := off - off%chunkBytes
	data := p.cache[base]
	if off-base >= int64(len(data)) {
		return nil
	}
	return data[off-base:]
}

// trimEnd drops a character cut in half at the end, trimStart one at the
// start. What is not UTF-8 at all is left alone.
func trimEnd(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i < len(b); i++ {
		if c := b[len(b)-i]; utf8.RuneStart(c) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			break
		}
	}
	return b
}

func trimStart(b []byte) []byte {
	for i := 0; i < utf8.UTFMax && i < len(b); i++ {
		if utf8.RuneStart(b[i]) {
			return b[i:]
		}
	}
	return b
}

// maxDecoded bounds what a Decoded source keeps in memory.
const maxDecoded = 64 << 20

// Decoded is a Source over a compressed object: the stream is decoded from its
// start as far as it is asked for, and kept, so paging back works too.
type Decoded struct {
	open func() (io.Reader, error)
	r    io.Reader
	buf  []byte
	done bool
	max  int
}

// NewDecoded reads through open's reader, which is opened on first use. The
// context it reads under is its own: it has to outlive any one page.
func NewDecoded(open func() (io.Reader, error)) *Decoded {
	return &Decoded{open: open, max: maxDecoded}
}

func (d *Decoded) Range(ctx context.Context, off, n int64, _ string) (model.ObjectRange, error) {
	if d.r == nil {
		r, err := d.open()
		if err != nil {
			return model.ObjectRange{}, err
		}
		d.r = r
	}
	for !d.done && int64(len(d.buf)) < off+n {
		if err := ctx.Err(); err != nil {
			return model.ObjectRange{}, err
		}
		if len(d.buf) >= d.max {
			return model.ObjectRange{}, fmt.Errorf("paging stops after %d MiB of decoded text; download the object to read on", d.max>>20)
		}
		part := make([]byte, chunkBytes)
		got, err := io.ReadFull(d.r, part)
		d.buf = append(d.buf, part[:got]...)
		if err == io.EOF || err == io.ErrUnexpectedEOF && got < len(part) {
			d.done = true
		} else if err != nil {
			return model.ObjectRange{}, err
		}
	}
	r := model.ObjectRange{Size: -1}
	if d.done {
		r.Size = int64(len(d.buf))
	}
	end := min(off+n, int64(len(d.buf)))
	if off < end {
		r.Data = d.buf[off:end]
	}
	return r, nil
}

func (d *Decoded) Stat(context.Context) (string, int64, error) {
	return "", 0, errors.New("a compressed object can only be read forward")
}
