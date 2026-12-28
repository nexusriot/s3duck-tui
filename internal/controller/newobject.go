package controller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

// fieldNewKey is the new-object form's key field, read back by label.
const fieldNewKey = "Key"

// newObjectKeyProblem is why key cannot name a new object ("" when it can).
func newObjectKeyProblem(key string) string {
	switch {
	case strings.TrimSpace(key) == "":
		return "type a name for the object"
	case strings.HasSuffix(key, "/"):
		return "type the object's name after the folder; a key ending in / is a folder (Ctrl+N makes those)"
	}
	return ""
}

// NewObject writes a new object from $EDITOR: ask for the key, open an empty
// file named after it (so the editor picks its syntax), and upload what was
// written. The counterpart of `e`, which edits an object that exists.
//
// It never replaces anything: a key that exists is refused before the editor
// opens, and checked again before the upload, since the editor may have been
// open for minutes. Either refusal after the editor ran keeps the text in a
// temp file whose path is reported.
func (c *Controller) NewObject() {
	if c.remoteOnly("New object") {
		return
	}
	if c.readOnlyBlocked("create objects") {
		return
	}
	bucket := c.pane().Bucket()
	if bucket == nil || bucket.Key == nil {
		c.error("New object", fmt.Errorf("open a bucket first"))
		return
	}
	editor, editorArgs, err := editorCommand(os.Getenv)
	if err != nil {
		c.error("New object", err)
		return
	}
	mdl := c.model

	var lay *shell.Layer
	form := tview.NewForm()
	form.SetTitle(" New object in $EDITOR — " + tview.Escape(*bucket.Key) + " ")
	form.AddInputField(fieldNewKey, c.pane().Path(), 60, nil, nil)
	form.SetBorder(true)
	form.AddButton("Open editor", func() {
		key := form.GetFormItemByLabel(fieldNewKey).(*tview.InputField).GetText()
		if p := newObjectKeyProblem(key); p != "" {
			c.error("New object", fmt.Errorf("%s", p))
			return
		}
		lay.Close()
		go c.writeNewObject(mdl, bucket, key, editor, editorArgs)
	})
	form.AddButton("Cancel", func() { lay.Close() })
	form.SetInputCapture(escapeCloses(&lay))
	lay = c.pushModal(form, 80, 7)
	c.view.App.SetFocus(form)
}

// keyFree reports whether nothing is stored at key. An answer other than
// "found" or "not found" is an error: creating blind could replace an object
// the HEAD failed to see.
func keyFree(ctx context.Context, mdl *model.Model, bucket *model.Object, key string) (bool, error) {
	_, err := mdl.HeadObject(ctx, bucket, key)
	if err == nil {
		return false, nil
	}
	if model.IsNotFound(err) {
		return true, nil
	}
	return false, err
}

// writeNewObject is NewObject after the key is chosen. Runs off the UI
// goroutine.
func (c *Controller) writeNewObject(mdl *model.Model, bucket *model.Object, key, editor string, editorArgs []string) {
	check := func() (bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return keyFree(ctx, mdl, bucket, key)
	}
	free, err := check()
	if err != nil {
		c.error("New object", fmt.Errorf("could not check whether %s exists: %v", key, err))
		return
	}
	if !free {
		c.error("New object", fmt.Errorf("%s already exists; highlight it and press e to edit it", key))
		return
	}

	tmp, err := os.CreateTemp("", "s3duck-new-*"+tempSuffix(key))
	if err != nil {
		c.error("New object", err)
		return
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	keepTemp := false
	defer func() {
		if !keepTemp {
			os.Remove(tmpPath)
		}
	}()

	suspended, runErr := c.runEditor(editor, editorArgs, tmpPath)
	if !suspended {
		c.error("New object", fmt.Errorf("could not suspend the UI"))
		return
	}
	data, readErr := os.ReadFile(tmpPath)
	if runErr != nil {
		if readErr == nil && len(data) > 0 {
			keepTemp = true
			c.error(fmt.Sprintf("New object: %s failed", editor), fmt.Errorf(
				"%v\nnothing was uploaded; your text is kept at %s", runErr, tmpPath))
			return
		}
		c.error(fmt.Sprintf("New object: %s failed", editor), runErr)
		return
	}
	if readErr != nil {
		c.error("New object: reading temp file back", readErr)
		return
	}
	if len(data) == 0 {
		c.success("Nothing written; no object created")
		return
	}

	// The second look: something may have written the key while the editor
	// was open, and this must create, never replace. The write below is
	// conditional too, which settles it where the server supports that.
	free, err = check()
	if err != nil || !free {
		keepTemp = true
		reason := "was created by someone else while you were writing"
		if err != nil {
			reason = fmt.Sprintf("could not be checked again (%v)", err)
		}
		c.error("New object: not saved", fmt.Errorf("%s %s; your text is kept at %s", key, reason, tmpPath))
		return
	}

	// An empty ObjectContent: the Content-Type comes from the key, the
	// encryption and checksum from the profile, as for an upload.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := mdl.CreateBytes(ctx, bucket, key, data, model.ObjectContent{}); err != nil {
		keepTemp = true
		if errors.Is(err, model.ErrExists) {
			c.error("New object: not saved", fmt.Errorf("%s was created by someone else while you were writing; your text is kept at %s", key, tmpPath))
			return
		}
		c.error("New object: upload failed", fmt.Errorf("%v\nyour text is kept at %s", err, tmpPath))
		return
	}
	size := humanize.IBytes(uint64(len(data)))
	c.logActivity("Created in %s: %s/%s (%s)", editor, *bucket.Key, key, size)
	c.success(fmt.Sprintf("Created %s (%s)", key, size))
	c.updateList()
}
