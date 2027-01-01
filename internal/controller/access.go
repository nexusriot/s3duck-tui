package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ops"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	u "github.com/nexusriot/s3duck-tui/internal/utils"
)

// Who can read an object. The details panel says what its ACL allows, leader A
// shows and changes it, and "Find public objects" looks for the ones open to
// everyone. Only the two canned ACLs are written: a hand-made list of grants is
// shown, not edited.

// accessDelay is how long the cursor rests on an object before its ACL is
// read, so that moving through a listing asks for nothing.
const accessDelay = 400 * time.Millisecond

// accessLines remembers what the details panel found out. UI goroutine only.
type accessLines struct {
	known map[string]string
	timer *time.Timer
}

func (c *Controller) accessKey(bucket *model.Object, obj *model.Object) string {
	return fmt.Sprintf("%p\x00%s\x00%s\x00%s", c.model, *bucket.Key, *obj.FullPath, deref(obj.Etag))
}

// accessLine is the details panel's text for obj, "" while it is not known;
// then it is on its way, if the cursor stays.
func (c *Controller) accessLine(name string, obj *model.Object) string {
	bucket := c.pane().Bucket()
	if c.model == nil || c.model.Cf.Anonymous || bucket == nil || bucket.Key == nil || obj.FullPath == nil {
		return ""
	}
	if c.access.timer != nil {
		c.access.timer.Stop()
	}
	mdl, key := c.model, c.accessKey(bucket, obj)
	// An endpoint without ACLs is asked once.
	whole := fmt.Sprintf("%p\x00%s", mdl, *bucket.Key)
	for _, k := range []string{whole, key} {
		if s, ok := c.access.known[k]; ok {
			return s
		}
	}
	c.access.timer = time.AfterFunc(accessDelay, func() {
		ctx, cancel := context.WithTimeout(context.Background(), bucketCallTimeout)
		defer cancel()
		acl := mdl.ObjectACL(ctx, bucket, *obj.FullPath)
		c.shell.Do(func() {
			if c.access.known == nil || len(c.access.known) > 5000 {
				c.access.known = map[string]string{}
			}
			if acl.State == model.ConfigUnsupported {
				key = whole
			}
			c.access.known[key] = acl.Label()
			if c.model == mdl && c.getSelectedObjectName() == name {
				c.fillDetails(name)
			}
		})
	})
	return ""
}

// plainURL is an object's unsigned URL, which works for a public object.
func (c *Controller) plainURL(bucket, key string) string {
	if strings.Contains(c.model.Cf.Url, "amazonaws.com") && c.model.Cf.Region != nil {
		return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", bucket, *c.model.Cf.Region, key)
	}
	return fmt.Sprintf("%s/%s/%s", c.model.Cf.Url, bucket, key)
}

func (c *Controller) copyText(what, text string) {
	if err := u.CopyToClipboard(text); err != nil {
		// Show it, so it can still be selected by hand.
		c.error("Clipboard unavailable", fmt.Errorf("%v\n\n%s", err, text))
		return
	}
	c.success(what + " copied to clipboard")
}

// aclText is the dialog's body.
func aclText(key string, acl model.ObjectACL, bucket model.BucketExposure) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nACL: %s\n", key, acl.Label())
	for _, g := range acl.Grants {
		fmt.Fprintf(&b, "%s — %s\n", g.Grantee, g.Permission)
	}
	b.WriteString("\n" + strings.Join(bucket.Lines(), "\n"))
	return b.String()
}

const (
	btnMakePrivate = "Make private"
	btnMakePublic  = "Make public-read"
	btnCopyURL     = "Copy URL"
)

// ObjectAccess shows who can read the highlighted object and offers the two
// canned ACLs, or offers them for the whole selection.
func (c *Controller) ObjectAccess() {
	if c.remoteOnly("Object access") {
		return
	}
	if c.isBulk() {
		c.bulkAccess()
		return
	}
	_, obj, ok := c.currentObject()
	if !ok || obj.Ot != model.File {
		return
	}
	bucket, key, mdl := c.pane().Bucket(), *obj.FullPath, c.model
	url := c.plainURL(*bucket.Key, key)
	wait, _, ctx, cancel := c.cancellableWait("Reading the ACL...")
	go func() {
		defer cancel()
		acl := mdl.ObjectACL(ctx, bucket, key)
		exposure := mdl.BucketExposure(ctx, bucket)
		cancelled := ctx.Err() != nil // the deferred cancel runs before the UI does
		c.shell.Do(func() {
			wait.Close()
			if cancelled {
				return
			}
			var buttons []string
			if acl.State != model.ConfigUnsupported && !exposure.ACLsDisabled && !c.readOnly() {
				buttons = append(buttons, btnMakePrivate, btnMakePublic)
			}
			if acl.Public || exposure.Policy == model.PolicyPublic {
				buttons = append(buttons, btnCopyURL)
			}
			// lay is assigned below; the handler runs after that.
			var lay *shell.Layer
			m := tview.NewModal().SetText(tview.Escape(aclText(key, acl, exposure))).
				AddButtons(append(buttons, "Close")).
				SetDoneFunc(func(_ int, label string) {
					lay.Close()
					switch label {
					case btnMakePrivate, btnMakePublic:
						c.setAccess(bucket, []string{key}, label == btnMakePublic)
					case btnCopyURL:
						c.copyText("URL", url)
					}
				})
			m.SetFocus(len(buttons)) // Enter closes; changing takes a choice
			lay = c.pushRaw(m)
		})
	}()
}

// bulkAccess is ObjectAccess for a selection.
func (c *Controller) bulkAccess() {
	if c.readOnlyBlocked("change object ACLs") {
		return
	}
	c.resolveBulk("Object access", func(bucket *model.Object, keys []string) {
		var lay *shell.Layer
		m := tview.NewModal().
			SetText(fmt.Sprintf("Access to %d object(s)\n\nEither choice replaces whatever grants each has now.", len(keys))).
			AddButtons([]string{btnMakePrivate, btnMakePublic, "Cancel"}).
			SetDoneFunc(func(_ int, label string) {
				lay.Close()
				if label == btnMakePrivate || label == btnMakePublic {
					c.setAccess(bucket, keys, label == btnMakePublic)
				}
			})
		m.SetFocus(2)
		lay = c.pushRaw(m)
	})
}

// setAccess writes a canned ACL to every key, after asking.
func (c *Controller) setAccess(bucket *model.Object, keys []string, public bool) {
	mdl := c.model
	access, what := "private", fmt.Sprintf("Make %d object(s) private?\n\nEvery other grant on them is removed.", len(keys))
	if public {
		access = "public-read"
		what = fmt.Sprintf("Make %d object(s) PUBLIC?\n\nAnyone on the internet who has the address can read them, without signing in.", len(keys))
	}
	c.access.known = nil
	c.runner().Start(&ops.Batch{
		Verb:    "access → " + access,
		Confirm: what,
		Keys:    keys,
		Apply: func(ctx context.Context, key string) error {
			if acl := mdl.ObjectACL(ctx, bucket, key); acl.State == model.ConfigSet && acl.Access == access {
				return ops.ErrUnchanged
			}
			return mdl.PutObjectCannedACL(ctx, bucket, key, public)
		},
	})
}

// FindPublicObjects reads the ACL of every object under the current prefix and
// lists the public ones.
func (c *Controller) FindPublicObjects() {
	if c.remoteOnly("Finding public objects") {
		return
	}
	bucket := c.pane().Bucket()
	if bucket == nil || bucket.Key == nil {
		c.error("Find public objects", fmt.Errorf("open a bucket first"))
		return
	}
	prefix, mdl := c.pane().Path(), c.model
	where := *bucket.Key + "/" + prefix
	folder := &model.Object{Ot: model.Folder, FullPath: &prefix}
	wait, _, ctx, cancel := c.cancellableWait("Listing " + where + " ...")
	go func() {
		defer cancel()
		keys, err := bulkTargets(ctx, mdl, bucket, []*model.Object{folder}, "", nil)
		c.shell.Do(wait.Close)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			c.error("Find public objects", err)
		case len(keys) == 0:
			c.success("There are no objects here")
		default:
			c.shell.Do(func() {
				c.confirmThen(fmt.Sprintf("Look for public objects in %s?\n\nThere is no request for many ACLs at once: this makes one for each of %s object(s). It can be cancelled.",
					where, humanCount(len(keys))), func() { c.scanPublic(mdl, bucket, where, keys) })
			})
		}
	}()
}

func (c *Controller) scanPublic(mdl *model.Model, bucket *model.Object, where string, keys []string) {
	wait, modal, ctx, cancel := c.cancellableWait("Reading ACLs ...")
	go func() {
		defer cancel()
		exposure := mdl.BucketExposure(ctx, bucket)
		last := time.Now()
		found, unread, first, err := mdl.PublicObjects(ctx, bucket, keys, func(done, public int) {
			if time.Since(last) < 200*time.Millisecond {
				return
			}
			last = time.Now()
			c.shell.Do(func() {
				modal.SetText(fmt.Sprintf("Reading ACLs ...\n\n%s of %s, %d public", humanCount(done), humanCount(len(keys)), public))
			})
		})
		cancelled := ctx.Err() != nil // the deferred cancel runs before the UI does
		c.shell.Do(func() {
			wait.Close()
			switch {
			case cancelled:
			case err != nil:
				c.error("Find public objects", fmt.Errorf("%w\n\n%s", err, strings.Join(exposure.Lines(), "\n")))
			default:
				c.presentPublic(bucket, where, len(keys), found, publicNotes(exposure, unread, first))
			}
		})
	}()
}

// publicNotes is what has to be read with the result: an empty one says
// nothing about a bucket whose policy is public.
func publicNotes(e model.BucketExposure, unread int, first error) []string {
	notes := e.Lines()
	if unread > 0 {
		notes = append(notes, fmt.Sprintf("%d object(s) could not be checked: %s", unread, model.ExplainShort(first)))
	}
	return notes
}

func (c *Controller) presentPublic(bucket *model.Object, where string, scanned int, found []model.PublicObject, notes []string) {
	text := strings.Join(notes, "\n")
	if len(found) == 0 {
		var lay *shell.Layer
		m := tview.NewModal().
			SetText(tview.Escape(fmt.Sprintf("No object ACL in %s is public (%s checked).\n\n%s", where, humanCount(scanned), text))).
			AddButtons([]string{"OK"}).SetDoneFunc(func(int, string) { lay.Close() })
		lay = c.pushRaw(m)
		return
	}
	var lay *shell.Layer
	list := tview.NewList().ShowSecondaryText(false)
	list.SetSelectedBackgroundColor(tcell.ColorBlue).SetSelectedTextColor(tcell.ColorWhite)
	for _, o := range found {
		key := o.Key
		list.AddItem(fmt.Sprintf("%s  [yellow]%s[-]", tview.Escape(key), tview.Escape(o.ACL.Access)), key, 0, func() {
			lay.Close()
			c.revealKey(key)
		})
	}
	list.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		switch {
		case ev.Key() == tcell.KeyEsc:
			lay.Close()
			return nil
		case ev.Key() == tcell.KeyRune && ev.Rune() == 'p':
			if c.readOnlyBlocked("change object ACLs") {
				return nil
			}
			lay.Close()
			keys := make([]string, len(found))
			for i, o := range found {
				keys[i] = o.Key
			}
			c.setAccess(bucket, keys, false)
			return nil
		}
		return ev
	})
	flex := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(tview.NewTextView().SetText(text), 2*len(notes), 0, false).
		AddItem(list, 0, 1, true)
	flex.SetBorder(true).SetTitle(fmt.Sprintf(" %d of %s public in %s — Enter: go there · p: make all private · Esc: close ",
		len(found), humanCount(scanned), tview.Escape(where)))
	lay = c.pushModalClamped(flex, 110, 30)
	c.view.App.SetFocus(list)
}
