package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/pager"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

const (
	// followEvery is how often a followed object is looked at (one HEAD),
	// unless settings.json says otherwise.
	followEvery = 2 * time.Second
	// followKeep is how much text a followed object keeps on screen.
	followKeep = 1 << 20
)

const pagerFooter = "[gray]↑↓/PgUp/PgDn[white] page · [gray]g G[white] start/end · [gray]/ n N[white] search · [gray]F[white] follow · [gray]r[white] raw · [gray]e[white] edit · [gray]q[white] close"

// previewPager is the text preview once it is open: the head it was opened
// with, and the pages after it. Its fields belong to the UI goroutine; a page
// is read on another, one at a time (busy).
type previewPager struct {
	c      *Controller
	mdl    *model.Model
	bucket *model.Object
	key    string
	ctype  string
	etag   string
	size   *int64

	// head is the first screen, rendered from headBytes bytes; whole says
	// they were the entire object.
	head      previewOutput
	headBytes int64
	whole     bool

	lay    *shell.Layer
	tv     *tview.TextView
	layout *tview.Flex
	foot   tview.Primitive

	p *pager.Pager
	// ctx ends with the overlay.
	ctx     context.Context
	cancel  context.CancelFunc
	release func()
	busy    bool

	// at is the page on screen, nil for the head.
	at      *pager.Page
	shown   previewOutput
	title   string
	showRaw bool

	stopFollow context.CancelFunc
	followed   []byte
	find       string
}

// codec is how the object is compressed, "" when it is not.
func (v *previewPager) codec() string {
	return v.head.codec
}

// headEnd is where the page after the head starts: at the last whole line, or
// where the hexdump stopped.
func (v *previewPager) headEnd() int64 {
	if v.head.binary {
		return min(hexdumpBytes, int64(len(v.head.text)))
	}
	if i := bytes.LastIndexByte(v.head.text, '\n'); i >= 0 {
		return int64(i + 1)
	}
	return int64(len(v.head.text))
}

// complete says the head shows everything there is.
func (v *previewPager) complete() bool {
	return v.whole && (!v.head.binary || len(v.head.text) <= hexdumpBytes) && (v.codec() == "" || len(v.head.text) < previewDecodedMax)
}

func (v *previewPager) open() {
	v.ctx, v.cancel = context.WithCancel(context.Background())
	v.release = func() {}
	size := int64(-1)
	if v.size != nil {
		size = *v.size
	}
	var src pager.Source = pager.Object{Model: v.mdl, Bucket: v.bucket, Key: v.key}
	if codec := v.codec(); codec != "" {
		size = -1
		src = pager.NewDecoded(func() (io.Reader, error) {
			body, _, err := v.mdl.OpenObject(v.ctx, v.bucket, v.key)
			if err != nil {
				return nil, err
			}
			r, done, err := decoder(codec, body)
			if err != nil {
				_ = body.Close()
				return nil, err
			}
			context.AfterFunc(v.ctx, func() { _ = body.Close() })
			_ = done // the decoder holds only memory; body is what must go
			return r, nil
		})
	}
	v.p = pager.New(src, v.etag, size)
	v.p.Binary = v.head.binary
	v.showHead()
	v.lay, v.tv, v.layout = v.c.openTextOverlay(v.title, v.shown.body, pagerFooter, v.key_)
	v.foot = v.layout.GetItem(1)
}

func (v *previewPager) suffix() string {
	if v.ctype == "" {
		return ""
	}
	return " · " + v.ctype
}

func (v *previewPager) showHead() {
	v.at = nil
	v.shown = v.head
	v.title = previewTitle(v.key, v.headBytes, v.size, v.head.label+v.suffix())
	v.showRaw = false
	if v.tv != nil {
		v.tv.SetText(v.head.body).SetTitle(v.title)
		v.tv.ScrollToBeginning()
	}
}

// renderPage renders a page after the head. Formats that need the document's
// start are shown as they are; line-oriented ones keep their columns.
func renderPage(key, ctype string, pg pager.Page, binary bool) previewOutput {
	if binary {
		return previewOutput{body: escapeForTextView(hexdumpAt(pg.Data, pg.From)), label: "hexdump", binary: true, text: pg.Data}
	}
	raw := escapeForTextView(sanitizeText(pg.Data))
	_, inner := compressionByName(key)
	plain := previewOutput{body: raw, label: "text", text: pg.Data}
	if pg.Cut {
		plain.label = "text · part of a longer line"
		return plain
	}
	if detectFormat(inner, ctype, pg.Data) == formatJSON {
		first, _, _ := bytes.Cut(pg.Data, []byte("\n"))
		if !json.Valid(first) {
			return plain
		}
	}
	if isProbablyBinary(pg.Data) {
		return plain
	}
	out := renderPreview(previewInput{key: inner, data: pg.Data, ctype: ctype, whole: true})
	out.label, _, _ = strings.Cut(out.label, " — first") // the title says which bytes
	return out
}

// pageTitle names the bytes on screen.
func pageTitle(key string, pg pager.Page, size int64, decoded bool, label string) string {
	of := "?"
	if size >= 0 {
		of = humanize.IBytes(uint64(size))
	}
	if decoded {
		of += " decoded"
	}
	return fmt.Sprintf(" %s — bytes %s–%s of %s (%s) ", tview.Escape(key),
		humanize.Comma(pg.From), humanize.Comma(pg.To), of, label)
}

func (v *previewPager) showPage(pg pager.Page, atEnd bool) {
	v.at = &pg
	v.shown = renderPage(v.key, v.ctype, pg, v.p.Binary)
	v.title = pageTitle(v.key, pg, v.p.Size(), v.codec() != "", v.shown.label+v.suffix())
	v.showRaw = false
	v.tv.SetText(v.shown.body).SetTitle(v.title)
	if atEnd {
		v.tv.ScrollToEnd()
	} else {
		v.tv.ScrollToBeginning()
	}
}

// load reads a page off the UI goroutine and shows it. atEnd scrolls to its
// bottom, for a page reached from below.
func (v *previewPager) load(read func(ctx context.Context) (pager.Page, error), atEnd bool) {
	if v.busy {
		return
	}
	v.busy = true
	v.tv.SetTitle(strings.TrimSuffix(v.title, " ") + " — reading... ")
	go func() {
		pg, err := read(v.ctx)
		v.c.shell.Do(func() {
			v.busy = false
			switch {
			case v.ctx.Err() != nil:
			case errors.Is(err, model.ErrObjectChanged):
				v.tv.SetTitle(v.title)
				v.note("The object was replaced since you opened it; close and open the preview again")
			case err != nil:
				v.tv.SetTitle(v.title)
				v.note(err.Error())
			case len(pg.Data) == 0:
				v.tv.SetTitle(v.title)
				v.note("End of the object")
			default:
				v.note("")
				v.showPage(pg, atEnd)
			}
		})
	}()
}

// note puts a message in the footer, or the keys back.
func (v *previewPager) note(s string) {
	if tv, ok := v.foot.(*tview.TextView); ok {
		if s == "" {
			tv.SetText(pagerFooter)
		} else {
			tv.SetText("[yellow]" + tview.Escape(s))
		}
	}
}

func (v *previewPager) next() {
	switch {
	case v.at == nil && !v.complete():
		from := v.headEnd()
		v.load(func(ctx context.Context) (pager.Page, error) { return v.p.Forward(ctx, from) }, false)
	case v.at != nil && !v.at.Last:
		from := v.at.To
		v.load(func(ctx context.Context) (pager.Page, error) { return v.p.Forward(ctx, from) }, false)
	default:
		v.note("End of the object")
	}
}

func (v *previewPager) prev() {
	switch {
	case v.at == nil:
	case v.at.From <= v.headEnd():
		v.showHead()
		v.tv.ScrollToEnd()
	default:
		to := v.at.From
		v.load(func(ctx context.Context) (pager.Page, error) { return v.p.Backward(ctx, to) }, true)
	}
}

func (v *previewPager) end() {
	if v.codec() != "" {
		v.note("A compressed object can only be read from the start: page down to go on")
		return
	}
	if v.at == nil && v.complete() || v.at != nil && v.at.Last {
		v.tv.ScrollToEnd()
		return
	}
	v.load(v.p.End, true)
}

// atTop and atBottom say whether scrolling further needs another page.
func (v *previewPager) atTop() bool {
	row, _ := v.tv.GetScrollOffset()
	return row <= 0
}

func (v *previewPager) atBottom() bool {
	row, _ := v.tv.GetScrollOffset()
	_, _, _, h := v.tv.GetInnerRect()
	return row+h >= v.tv.GetOriginalLineCount()
}

func (v *previewPager) close() {
	v.cancel()
	v.lay.Close()
}

// key_ handles the keys the text view does not.
func (v *previewPager) key_(ev *tcell.EventKey, _ *shell.Layer, _ *tview.TextView) bool {
	following := v.stopFollow != nil
	switch ev.Key() {
	case tcell.KeyEsc, tcell.KeyEnter, tcell.KeyTab:
		if following && ev.Key() == tcell.KeyEsc {
			v.unfollow()
			return true
		}
		v.close()
		return true
	case tcell.KeyPgDn, tcell.KeyDown, tcell.KeyCtrlF:
		if !following && v.atBottom() {
			v.next()
			return true
		}
	case tcell.KeyPgUp, tcell.KeyUp, tcell.KeyCtrlB:
		if !following && v.atTop() {
			v.prev()
			return true
		}
	case tcell.KeyEnd:
		if !following {
			v.end()
			return true
		}
	case tcell.KeyHome:
		if !following {
			v.showHead()
			return true
		}
	case tcell.KeyRune:
		return v.rune(ev.Rune())
	}
	return false
}

func (v *previewPager) rune(r rune) bool {
	switch r {
	case 'q', 'Q':
		v.close()
	case 'F':
		if v.stopFollow != nil {
			v.unfollow()
		} else {
			v.follow()
		}
	case '/':
		v.askSearch()
	case 'n', 'N':
		v.search(r == 'n')
	case 'e':
		v.close()
		v.c.EditObject()
	case 'g', 'G', 'j', 'k', 'r':
		if v.stopFollow != nil {
			return r == 'r'
		}
		switch r {
		case 'g':
			v.showHead()
		case 'G':
			v.end()
		case 'j':
			if !v.atBottom() {
				return false
			}
			v.next()
		case 'k':
			if !v.atTop() {
				return false
			}
			v.prev()
		case 'r':
			v.toggleRaw()
		}
	default:
		return false
	}
	return true
}

// toggleRaw swaps the formatted text for the bytes as they are. Formatting is
// a reading aid, and every aid hides something (a CSV cell's real quoting, a
// JSON file's own layout).
func (v *previewPager) toggleRaw() {
	if v.shown.raw == "" {
		return
	}
	v.showRaw = !v.showRaw
	body, title := v.shown.body, v.title
	if v.showRaw {
		body = v.shown.raw
		if v.at == nil {
			title = previewTitle(v.key, v.headBytes, v.size, "raw"+v.suffix())
		} else {
			title = pageTitle(v.key, *v.at, v.p.Size(), v.codec() != "", "raw"+v.suffix())
		}
	}
	v.tv.SetText(body).SetTitle(title)
	v.tv.ScrollToBeginning()
}

// askSearch swaps the footer for an input line.
func (v *previewPager) askSearch() {
	in := tview.NewInputField().SetLabel("/").SetText("")
	old := v.foot
	v.layout.RemoveItem(old)
	v.layout.AddItem(in, 1, 0, false)
	in.SetDoneFunc(func(k tcell.Key) {
		v.layout.RemoveItem(in)
		v.layout.AddItem(old, 1, 0, false)
		v.c.view.App.SetFocus(v.tv)
		if k == tcell.KeyEnter && in.GetText() != "" {
			v.find = in.GetText()
			v.search(true)
		}
	})
	v.c.view.App.SetFocus(in)
}

// matchLines returns the numbers of the lines holding what, ignoring case.
func matchLines(text, what string) []int {
	what = strings.ToLower(what)
	var out []int
	for i, l := range strings.Split(text, "\n") {
		if strings.Contains(strings.ToLower(l), what) {
			out = append(out, i)
		}
	}
	return out
}

// search goes to the next (or previous) line on this page that holds the text,
// and wraps.
func (v *previewPager) search(forward bool) {
	if v.find == "" {
		return
	}
	hits := matchLines(v.tv.GetText(true), v.find)
	if len(hits) == 0 {
		v.note(fmt.Sprintf("%q is not on this page", v.find))
		return
	}
	row, _ := v.tv.GetScrollOffset()
	i := nextHit(hits, row, forward)
	// The bottom of the text cannot scroll to the top of the box, so the note
	// says which line it is.
	v.tv.ScrollTo(hits[i], 0)
	v.note(fmt.Sprintf("%q: line %d of this page, match %d of %d (n next, N previous)", v.find, hits[i]+1, i+1, len(hits)))
}

// nextHit picks from hits, which are in order, the one after row, or before.
func nextHit(hits []int, row int, forward bool) int {
	if forward {
		for i, h := range hits {
			if h > row {
				return i
			}
		}
		return 0
	}
	for i := len(hits) - 1; i >= 0; i-- {
		if hits[i] < row {
			return i
		}
	}
	return len(hits) - 1
}

// follow jumps to the end of the object as it is now and keeps up with it.
func (v *previewPager) follow() {
	if v.codec() != "" || v.head.binary {
		v.note("Only an uncompressed text object can be followed")
		return
	}
	ctx, stop := context.WithCancel(v.ctx)
	v.stopFollow = stop
	every := followEvery
	if s := v.c.settings.FollowSeconds; s > 0 {
		every = time.Duration(s * float64(time.Second))
	}
	src := pager.Object{Model: v.mdl, Bucket: v.bucket, Key: v.key}
	f := pager.Follow(src, "", -1, nil)
	f.Skip = true
	go func() {
		for ctx.Err() == nil {
			u, err := f.Poll(ctx)
			v.c.shell.Do(func() {
				if ctx.Err() == nil {
					v.showFollowed(u, err)
				}
			})
			if err == nil && u.More {
				continue
			}
			select {
			case <-ctx.Done():
			case <-time.After(every):
			}
		}
	}()
}

func (v *previewPager) showFollowed(u pager.Update, err error) {
	status := "following"
	switch {
	case err != nil && model.IsNotFound(err):
		status = "following — the object is gone"
	case err != nil:
		status = "following — " + model.ExplainShort(err)
	}
	if u.Restarted {
		if v.followed != nil {
			v.note("The object was replaced; showing the end of the new one")
		} else {
			v.note("F or Esc stops following")
		}
		v.followed = []byte{}
	}
	v.tv.SetTitle(fmt.Sprintf(" %s — %s ", tview.Escape(v.key), tview.Escape(status)))
	if !u.Restarted && len(u.Data) == 0 {
		return
	}
	v.followed = append(v.followed, u.Data...)
	if n := len(v.followed) - followKeep; n > 0 {
		if i := bytes.IndexByte(v.followed[n:], '\n'); i >= 0 {
			n += i + 1
		}
		v.followed = bytes.Clone(v.followed[n:])
	}
	v.tv.SetText(escapeForTextView(sanitizeText(v.followed)))
	v.tv.ScrollToEnd()
}

// unfollow goes back to paging, at the end of the object as it is now.
func (v *previewPager) unfollow() {
	v.stopFollow()
	v.stopFollow, v.followed = nil, nil
	v.p = pager.New(pager.Object{Model: v.mdl, Bucket: v.bucket, Key: v.key}, "", -1)
	v.note("")
	v.load(func(ctx context.Context) (pager.Page, error) {
		if _, err := v.p.Forward(ctx, 0); err != nil { // learns the size
			return pager.Page{}, err
		}
		return v.p.End(ctx)
	}, true)
}
