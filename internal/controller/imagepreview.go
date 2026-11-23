package controller

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"strings"

	"github.com/dustin/go-humanize"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/imgterm"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

// imagePreviewMax caps how much of an image is fetched. An image cannot be
// previewed from its head the way text can — every format needs the whole
// file to draw anything — so the preview's ranged-GET economy does not apply
// and a cap stands in for it.
const imagePreviewMax = 32 << 20

// imageBox draws an image in half blocks, refitting it whenever its size
// changes (a terminal resize, the overlay clamped smaller).
type imageBox struct {
	*tview.Box
	img          *image.RGBA
	cells        [][]imgterm.Cell
	cellW, cellH int // the size cells were computed for
}

func newImageBox(img *image.RGBA) *imageBox {
	return &imageBox{Box: tview.NewBox(), img: img}
}

// Draw implements tview.Primitive. The colours are RGB, which a theme does
// not remap: a picture is drawn as it is.
func (b *imageBox) Draw(screen tcell.Screen) {
	b.Box.DrawForSubclass(screen, b)
	x, y, w, h := b.GetInnerRect()
	if w <= 0 || h <= 0 {
		return
	}
	if w != b.cellW || h != b.cellH {
		b.cells = imgterm.HalfBlocks(b.img, w, h)
		b.cellW, b.cellH = w, h
	}
	if len(b.cells) == 0 {
		return
	}
	ox := x + (w-len(b.cells[0]))/2
	oy := y + (h-len(b.cells))/2
	for cy, row := range b.cells {
		for cx, c := range row {
			st := tcell.StyleDefault.
				Foreground(tcell.NewRGBColor(int32(c.Top.R), int32(c.Top.G), int32(c.Top.B))).
				Background(tcell.NewRGBColor(int32(c.Bottom.R), int32(c.Bottom.G), int32(c.Bottom.B)))
			screen.SetContent(ox+cx, oy+cy, '▀', nil, st)
		}
	}
}

// isImageObject reports whether the preview should treat key as a picture:
// by its name, or by the Content-Type the head read reported.
func isImageObject(key, ctype string) bool {
	return imgterm.IsImageName(key) || imgterm.IsImageType(ctype)
}

// imageTooLarge is the refusal for an image over the fetch cap, or "".
func imageTooLarge(size *int64) string {
	if size != nil && *size > imagePreviewMax {
		return fmt.Sprintf("the image is %s; previews fetch at most %s (download it instead)",
			humanize.IBytes(uint64(*size)), humanize.IBytes(imagePreviewMax))
	}
	return ""
}

// previewImage fetches a whole image object, decodes it and shows it.
func (c *Controller) previewImage(mdl *model.Model, bucket *model.Object, key string, size *int64) {
	if why := imageTooLarge(size); why != "" {
		c.error("Preview", fmt.Errorf("%s", why))
		return
	}
	wait, _, ctx, cancel := c.cancellableWait(fmt.Sprintf("Reading %s ...", key))
	go func() {
		defer cancel()
		data, err := fetchCapped(ctx, mdl, bucket, key, imagePreviewMax)
		var img *image.RGBA
		var format string
		if err == nil {
			img, format, err = imgterm.Decode(data)
		}
		c.shell.Do(wait.Close)
		// Not a picture after all — a ".png" holding text, an
		// "image/png" that is HTML: show what it is instead.
		if errors.Is(err, image.ErrFormat) {
			c.shell.Do(func() { c.previewText(mdl, bucket, key, size, false) })
			return
		}
		if err != nil {
			if ctx.Err() == nil {
				c.error("Preview failed", err)
			}
			return
		}
		c.showImage(key, img, format, int64(len(data)))
	}()
}

// fetchCapped reads a whole object of at most limit bytes.
func fetchCapped(ctx context.Context, mdl *model.Model, bucket *model.Object, key string, limit int64) ([]byte, error) {
	body, st, err := mdl.OpenObject(ctx, bucket, key)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	if st.Size > limit {
		return nil, fmt.Errorf("the object is %s, over the %s preview cap",
			humanize.IBytes(uint64(st.Size)), humanize.IBytes(uint64(limit)))
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the object is over the %s preview cap", humanize.IBytes(uint64(limit)))
	}
	return data, nil
}

// imageFooter is the overlay's key line; f is offered only where a graphics
// protocol is known to work.
func imageFooter(p imgterm.Protocol) string {
	parts := []string{}
	if p != imgterm.None {
		parts = append(parts, fmt.Sprintf("[gray]f[white] full resolution (%s)", p))
	}
	parts = append(parts, "[gray]Esc/q[white] close")
	return strings.Join(parts, " · ")
}

// showImage is the image overlay: half blocks in the TUI, and with f the
// same picture at the terminal's own resolution through its graphics
// protocol, with the TUI suspended while it is on screen.
func (c *Controller) showImage(key string, img *image.RGBA, format string, n int64) {
	proto, protoErr := imgterm.Detect(os.Getenv)
	title := fmt.Sprintf(" %s — %s %d×%d, %s ", tview.Escape(key), format,
		img.Rect.Dx(), img.Rect.Dy(), humanize.IBytes(uint64(n)))
	c.shell.Do(func() {
		var lay *shell.Layer
		box := newImageBox(img)
		box.SetBorder(true).SetTitle(title)
		foot := tview.NewTextView().SetDynamicColors(true)
		footer := imageFooter(proto)
		if protoErr != nil {
			footer = "[red]" + tview.Escape(protoErr.Error()) + "[-] · " + footer
		}
		foot.SetText(footer)
		layout := tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(box, 0, 1, true).
			AddItem(foot, 1, 0, false)
		box.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
			switch {
			case ev.Key() == tcell.KeyEsc || ev.Key() == tcell.KeyEnter:
				lay.Close()
				return nil
			case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
				lay.Close()
				return nil
			case ev.Key() == tcell.KeyRune && ev.Rune() == 'f' && proto != imgterm.None:
				go c.showImageFull(key, img, proto)
				return nil
			}
			return ev
		})
		// The overlay fills the page area as it is at each draw, not a
		// size fixed when it opened: pushed at a fixed size, shrinking the
		// terminal left a box larger than the screen, and the picture was
		// drawn over the header and every border.
		lay = c.pushRaw(layout)
		c.view.App.SetFocus(box)
	})
}

// showImageFull suspends the TUI and draws img with the terminal's graphics
// protocol, filling the screen, until Enter.
func (c *Controller) showImageFull(key string, img *image.RGBA, proto imgterm.Protocol) {
	w, h := c.view.ContentSize()
	cols, rows := w+2, h+3 // the whole terminal, less a header and a prompt line
	if cols <= 0 || rows <= 0 {
		cols, rows = 80, 21
	}
	cw, ch := imgterm.CellPixels()
	seq, err := imgterm.Encode(proto, img, cols, rows, cw, ch)
	if err != nil {
		c.error("Full-resolution preview", err)
		return
	}
	suspended := c.view.App.Suspend(func() {
		out := bufio.NewWriter(os.Stdout)
		fmt.Fprintf(out, "\x1b[2J\x1b[H%s\r\n", key)
		out.WriteString(seq)
		fmt.Fprintf(out, "\r\n[%s] Press Enter to return ", proto)
		_ = out.Flush()
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		os.Stdout.WriteString(imgterm.Clear(proto) + "\x1b[2J")
	})
	c.shell.Do(func() {})
	if !suspended {
		c.error("Full-resolution preview", fmt.Errorf("could not suspend the UI"))
	}
}
