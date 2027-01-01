package controller

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

// The lifecycle and CORS rules, edited as JSON in $EDITOR from the bucket
// dashboard: checked before anything is sent, shown as a diff with what they
// will do in words, and written only after that.

// bucketRules is one kind of rules, as the editor needs it.
type bucketRules struct {
	name string
	// read returns the document, nil when the bucket has none.
	read func(ctx context.Context) ([]byte, error)
	// check parses an edited document and says what it does.
	check  func(doc []byte) (effects []string, err error)
	write  func(ctx context.Context, doc []byte) error
	remove func(ctx context.Context) error
	// section is where the dashboard shows them.
	section model.ConfigSection
	// lost is what deleting the rules means.
	lost      string
	templates []model.RuleTemplate
}

func rulesOf(mdl *model.Model, bucket *model.Object) []bucketRules {
	return []bucketRules{{
		name:    "Lifecycle",
		section: model.SectionLifecycle,
		read: func(ctx context.Context) ([]byte, error) {
			l, err := mdl.BucketLifecycle(ctx, bucket)
			if err != nil || l == nil {
				return nil, err
			}
			return l.JSON(), nil
		},
		check: func(doc []byte) ([]string, error) {
			l, err := model.ParseLifecycle(doc)
			return l.Effects(), err
		},
		write: func(ctx context.Context, doc []byte) error {
			l, err := model.ParseLifecycle(doc)
			if err != nil {
				return err
			}
			return mdl.PutBucketLifecycle(ctx, bucket, l)
		},
		remove:    func(ctx context.Context) error { return mdl.DeleteBucketLifecycle(ctx, bucket) },
		lost:      "Nothing expires, moves to another class or is cleaned up on a schedule any more.",
		templates: model.LifecycleTemplates(),
	}, {
		name:    "CORS",
		section: model.SectionCORS,
		read: func(ctx context.Context) ([]byte, error) {
			r, err := mdl.BucketCORS(ctx, bucket)
			if err != nil || r == nil {
				return nil, err
			}
			return r.JSON(), nil
		},
		check: func(doc []byte) ([]string, error) {
			r, err := model.ParseCORS(doc)
			return r.Effects(), err
		},
		write: func(ctx context.Context, doc []byte) error {
			r, err := model.ParseCORS(doc)
			if err != nil {
				return err
			}
			return mdl.PutBucketCORS(ctx, bucket, r)
		},
		remove:    func(ctx context.Context) error { return mdl.DeleteBucketCORS(ctx, bucket) },
		lost:      "Pages of other sites can no longer reach the bucket from a browser.",
		templates: model.CORSTemplates(),
	}}
}

// chooseRules asks which rules to act on.
func (c *Controller) chooseRules(verb string, rules []bucketRules, then func(bucketRules)) {
	var lay *shell.Layer
	names := make([]string, 0, len(rules)+1)
	for _, r := range rules {
		names = append(names, r.name)
	}
	m := tview.NewModal().SetText(verb + " which rules?").AddButtons(append(names, "Cancel")).
		SetDoneFunc(func(i int, _ string) {
			lay.Close()
			if i >= 0 && i < len(rules) {
				then(rules[i])
			}
		})
	lay = c.pushRaw(m)
}

// editRules opens a kind of rules in the editor. done runs on the UI goroutine
// after a save.
func (c *Controller) editRules(bucket string, r bucketRules, done func()) {
	wait, _, ctx, cancel := c.cancellableWait("Reading the " + r.name + " rules ...")
	go func() {
		defer cancel()
		doc, err := r.read(ctx)
		cancelled := ctx.Err() != nil // the deferred cancel runs before the UI does
		c.shell.Do(func() {
			wait.Close()
			switch {
			case cancelled:
			case err != nil:
				c.error(r.name, err)
			case doc != nil:
				go c.runRulesEditor(bucket, r, doc, doc, done)
			default:
				c.chooseTemplate(r, func(start []byte) { go c.runRulesEditor(bucket, r, nil, start, done) })
			}
		})
	}()
}

// chooseTemplate offers starting points for a bucket with nothing configured.
func (c *Controller) chooseTemplate(r bucketRules, then func([]byte)) {
	var lay *shell.Layer
	list := tview.NewList().ShowSecondaryText(false)
	list.SetBorder(true).SetTitle(" No " + r.name + " rules yet — start from ")
	list.SetSelectedBackgroundColor(tcell.ColorBlue).SetSelectedTextColor(tcell.ColorWhite)
	for _, t := range r.templates {
		list.AddItem(t.Name, "", 0, func() {
			lay.Close()
			then(t.Doc)
		})
	}
	list.SetInputCapture(escapeCloses(&lay))
	lay = c.pushModalClamped(list, 64, len(r.templates)+2)
	c.view.App.SetFocus(list)
}

// runRulesEditor edits start, checks the result and asks before writing it. old
// is what the bucket has, nil for nothing. The text is kept in a file, which
// every message about a failure names. Off the UI goroutine.
func (c *Controller) runRulesEditor(bucket string, r bucketRules, old, start []byte, done func()) {
	editor, args, err := editorCommand(os.Getenv)
	if err != nil {
		c.error(r.name, err)
		return
	}
	tmp, err := os.CreateTemp("", "s3duck-"+strings.ToLower(r.name)+"-*.json")
	if err != nil {
		c.error(r.name, err)
		return
	}
	path := tmp.Name()
	_, err = tmp.Write(start)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		c.error(r.name, err)
		return
	}
	c.editRulesFile(bucket, r, old, start, path, editor, args, done)
}

func (c *Controller) editRulesFile(bucket string, r bucketRules, old, start []byte, path, editor string, args []string, done func()) {
	suspended, runErr := c.runEditor(editor, args, path)
	edited, err := os.ReadFile(path)
	switch {
	case !suspended:
		_ = os.Remove(path)
		c.error(r.name, fmt.Errorf("could not suspend the UI"))
		return
	case err != nil:
		c.error(r.name, err)
		return
	case runErr != nil && !bytes.Equal(edited, start):
		c.error(editor+" failed", fmt.Errorf("%v\nnothing was saved; your text is kept at %s", runErr, path))
		return
	case runErr != nil:
		_ = os.Remove(path)
		c.error(editor+" failed", runErr)
		return
	case old != nil && bytes.Equal(edited, old):
		_ = os.Remove(path)
		c.success("Not modified")
		return
	}
	effects, err := r.check(edited)
	if err != nil {
		c.shell.Do(func() {
			c.confirmThen(fmt.Sprintf("These %s rules cannot be saved:\n\n%v\n\nEdit them again? Your text is kept at %s", r.name, err, path),
				func() { go c.editRulesFile(bucket, r, old, start, path, editor, args, done) })
		})
		return
	}
	c.shell.Do(func() { c.reviewRules(bucket, r, old, edited, effects, path, done) })
}

// rulesReview is the text shown before a save: what the rules do, then what
// changes.
func rulesReview(old, edited []byte, effects []string) string {
	var b strings.Builder
	b.WriteString("[green]These rules mean:[-]\n")
	for _, e := range effects {
		line := tview.Escape(e)
		if strings.Contains(e, "DELETED") || strings.Contains(e, "ANY website") {
			line = "[red]" + line + "[-]"
		}
		b.WriteString("  • " + line + "\n")
	}
	b.WriteString("\n")
	diff, err := unifiedDiff(string(old), string(edited), "now", "edited")
	if err != nil {
		diff = tview.Escape(string(edited))
	}
	b.WriteString(diff)
	return b.String()
}

func (c *Controller) reviewRules(bucket string, r bucketRules, old, edited []byte, effects []string, path string, done func()) {
	c.openTextOverlay(fmt.Sprintf(" Save the %s rules of %s? ", r.name, tview.Escape(bucket)), rulesReview(old, edited, effects),
		"[gray]↑↓/PgUp/PgDn[white] scroll · [gray]y[white] save these rules · [gray]Esc[white] do not save",
		func(ev *tcell.EventKey, lay *shell.Layer, _ *tview.TextView) bool {
			switch {
			case ev.Key() == tcell.KeyRune && ev.Rune() == 'y':
				lay.Close()
				go c.saveRules(bucket, r, old, edited, path, done)
				return true
			case ev.Key() == tcell.KeyEsc, ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
				lay.Close()
				c.success("Not saved; your text is kept at " + path)
				return true
			}
			// Enter closes other overlays; here it would look like a yes.
			return ev.Key() == tcell.KeyEnter
		})
}

func (c *Controller) saveRules(bucket string, r bucketRules, old, edited []byte, path string, done func()) {
	ctx, cancel := context.WithTimeout(context.Background(), bucketCallTimeout)
	defer cancel()
	// A save replaces every rule, so it must not replace ones nobody saw.
	now, err := r.read(ctx)
	if err == nil && !bytes.Equal(now, old) {
		err = fmt.Errorf("the rules were changed by someone else while you were editing")
	}
	if err == nil {
		err = r.write(ctx, edited)
	}
	if err != nil {
		c.error("The "+r.name+" rules were not saved", fmt.Errorf("%w\n\nYour text is kept at %s", err, path))
		return
	}
	_ = os.Remove(path)
	c.logActivity("%s rules of %s replaced", r.name, bucket)
	c.shell.Do(done) // the reloaded dashboard shows them
}

// deleteRules removes a kind of rules, after asking.
func (c *Controller) deleteRules(bucket string, r bucketRules, done func()) {
	c.confirmThen(fmt.Sprintf("Delete every %s rule of %s?\n\n%s", r.name, bucket, r.lost), func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), bucketCallTimeout)
			defer cancel()
			if err := r.remove(ctx); err != nil {
				c.error("Deleting the "+r.name+" rules failed", err)
				return
			}
			c.logActivity("%s rules of %s deleted", r.name, bucket)
			c.shell.Do(done)
		}()
	})
}
