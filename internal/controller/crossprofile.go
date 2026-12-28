package controller

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/ops"
	"github.com/nexusriot/s3duck-tui/internal/profile"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

// crossDstKey maps a source key onto the destination prefix, keeping the tail
// relative to the source location — so copying the folder "photos/" from
// "backups/" preserves "photos/…" under the destination prefix rather than
// flattening or double-nesting it.
func crossDstKey(srcPrefix, dstPrefix, key string) string {
	return dstPrefix + strings.TrimPrefix(key, srcPrefix)
}

// modelConfigFor translates a stored profile into the model's connection
// config; see profile.ModelConfig, which the headless commands share.
func modelConfigFor(p *cfg.Config) model.Config {
	return profile.ModelConfig(p)
}

// modelForProfile builds an independent client for another profile, the same
// way opening the profile would.
func modelForProfile(p *cfg.Config) (*model.Model, error) {
	return model.NewModel(modelConfigFor(p))
}

// CopyToProfile copies the marked objects — or the highlighted one — to a
// bucket in a *different profile*, streaming each object through this process
// (GET here → PUT there). This is the one copy that works across endpoints;
// the server-side Ctrl+Y copy requires both buckets behind one endpoint.
// Runs on the UI goroutine.
func (c *Controller) CopyToProfile() {
	if c.remoteOnly("Cross-profile copy") {
		return
	}
	if c.pane().Bucket() == nil || c.view.List.GetItemCount() == 0 {
		return
	}

	names := c.selectedNames()
	if len(names) == 0 {
		n := c.getSelectedObjectName()
		if n == "" || n == ".." {
			return
		}
		names = []string{n}
	}
	var items []copyMoveItem
	for _, n := range names {
		o, ok := c.pane().Lookup(n)
		if !ok || (o.Ot != model.File && o.Ot != model.Folder) {
			continue
		}
		it := copyMoveItem{
			shortName: *o.Key,
			srcKey:    *o.FullPath,
			isFolder:  o.Ot == model.Folder,
		}
		// Size captured HERE, on the UI goroutine, while the listing still
		// shows these objects. The transfer goroutine used to look sizes up
		// by short name in the FullPath-keyed map — a guaranteed miss below
		// the bucket root, so totals were 0 and progress/ETA garbage.
		if o.Size != nil {
			it.size = *o.Size
			it.sized = o.Ot == model.File
		}
		items = append(items, it)
	}
	if len(items) == 0 {
		return
	}
	// The source client, before any goroutine: a profile switch mid-flow must
	// not swap the endpoint the objects are read from.
	src := c.model

	var others []*cfg.Config
	for _, p := range c.params.Config {
		if p != nil && (c.activeConfig == nil || p.Name != c.activeConfig.Name) {
			others = append(others, p)
		}
	}
	if len(others) == 0 {
		c.error("Copy to profile", fmt.Errorf("no other profiles configured"))
		return
	}

	srcBucket := c.pane().Bucket()
	srcPrefix := model.NormalizePrefix(c.pane().Path())

	names = names[:0]
	for _, p := range others {
		names = append(names, p.Name)
	}

	var lay *shell.Layer
	form := tview.NewForm()
	form.SetTitle(fmt.Sprintf(" Copy %d item(s) to another profile ", len(items)))
	form.AddDropDown("Destination profile", names, 0, nil)
	form.SetBorder(true)
	form.AddButton("Next", func() {
		i, _ := form.GetFormItemByLabel("Destination profile").(*tview.DropDown).GetCurrentOption()
		lay.Close()
		if i < 0 || i >= len(others) {
			return
		}
		c.pickCrossDestination(items, src, srcBucket, srcPrefix, others[i])
	})
	form.AddButton("Cancel", func() { lay.Close() })
	form.SetInputCapture(escapeCloses(&lay))

	lay = c.pushModal(form, 60, 9)
}

// pickCrossDestination builds the destination client, lists its buckets, and
// asks for bucket + prefix. Runs on the UI goroutine; the listing is not.
func (c *Controller) pickCrossDestination(items []copyMoveItem, src *model.Model, srcBucket *model.Object, srcPrefix string, dstProfile *cfg.Config) {
	// The read-only flag that matters here belongs to the *destination*
	// profile: this copy writes there and only reads here.
	if dstProfile != nil && dstProfile.ReadOnly {
		c.error("Read-only destination", fmt.Errorf(
			"%q is marked read-only, so it cannot be copied into", dstProfile.Name))
		return
	}
	wait := c.wait(fmt.Sprintf("Connecting to %s...", dstProfile.Name))

	go func() {
		dst, err := modelForProfile(dstProfile)
		if err != nil {
			c.shell.Do(wait.Close)
			c.error(fmt.Sprintf("Cannot connect to %s", dstProfile.Name), err)
			return
		}
		buckets, err := dst.ListBuckets(context.Background())
		if err != nil {
			c.shell.Do(wait.Close)
			c.error(fmt.Sprintf("Cannot list buckets on %s", dstProfile.Name), err)
			return
		}
		var bucketNames []string
		for _, b := range buckets {
			if b != nil && b.Key != nil {
				bucketNames = append(bucketNames, *b.Key)
			}
		}
		if len(bucketNames) == 0 {
			c.shell.Do(wait.Close)
			c.error("Copy to profile", fmt.Errorf("profile %s has no buckets", dstProfile.Name))
			return
		}

		c.shell.Do(func() {
			wait.Close()

			var lay *shell.Layer
			form := tview.NewForm()
			form.SetTitle(fmt.Sprintf(" Destination on %s ", tview.Escape(dstProfile.Name)))
			form.AddDropDown("Bucket", bucketNames, 0, nil)
			form.AddInputField("Prefix", "", 50, nil, nil)
			form.SetBorder(true)
			form.AddButton("Copy", func() {
				_, bucketName := form.GetFormItemByLabel("Bucket").(*tview.DropDown).GetCurrentOption()
				prefix := model.NormalizeTypedPrefix(form.GetFormItemByLabel("Prefix").(*tview.InputField).GetText())
				lay.Close()
				c.runCrossCopy(items, src, srcBucket, srcPrefix, dst, dstProfile.Name, bucketName, prefix, false)
			})
			form.AddButton("Cancel", func() { lay.Close() })
			form.SetInputCapture(escapeCloses(&lay))

			lay = c.pushModal(form, 66, 11)
		})
	}()
}

// runCrossCopy expands folders into concrete objects, asks about what they
// would replace, and hands the list to the shared runner as an ops.CrossCopy:
// every object is streamed through this process. A copy never modifies the
// source; a move (between panes on different profiles) removes what it copied.
func (c *Controller) runCrossCopy(items []copyMoveItem, src *model.Model, srcBucket *model.Object, srcPrefix string, dst *model.Model, dstProfileName, dstBucketName, dstPrefix string, isMove bool) {
	title := "Copy to profile"
	if isMove {
		title = "Move to profile"
	}
	dstBucket := model.BucketObject(dstBucketName)
	workers := c.transferWorkers()
	wait, _, ctx, cancel := c.cancellableWait("Listing what to transfer...")
	go func() {
		defer cancel()
		list, markers, err := expandCross(ctx, items, src, srcBucket, srcPrefix, dstPrefix)
		var conflicts []string
		if err == nil && len(list) > 0 {
			// The same guard the same-endpoint copies get: say what would be
			// replaced on the other profile before replacing it.
			keys := make([]string, 0, len(list))
			for _, it := range list {
				keys = append(keys, it.DstKey)
			}
			if conflicts, err = dst.Conflicts(ctx, dstBucket, keys); err != nil {
				err = fmt.Errorf("checking the destination: %w", err)
			}
		}
		canceled := ctx.Err() != nil
		c.shell.Do(func() {
			wait.Close()
			start := func(skip map[string]bool) {
				kept := list[:0:0]
				for _, it := range list {
					if !skip[it.DstKey] {
						kept = append(kept, it)
					}
				}
				if len(kept) == 0 {
					c.success("Nothing to copy: every object was skipped")
					return
				}
				if len(kept) < len(list) {
					markers = nil // the folders stay, with what was kept
				}
				c.runner().Start(&ops.CrossCopy{
					Move: isMove,
					Title: fmt.Sprintf("%s/%s → %s:%s/%s",
						*srcBucket.Key, srcPrefix, dstProfileName, dstBucketName, dstPrefix),
					Items: kept, Markers: markers,
					Store:   ops.ModelCross{Src: src, Dst: dst, SrcBucket: srcBucket, DstBucket: dstBucket},
					Workers: workers, Gate: c.queue,
				})
			}
			switch {
			case canceled: // the user's decision, not a failure
			case err != nil:
				c.error(title, err)
			case len(list) == 0:
				c.error(title, fmt.Errorf("nothing to copy"))
			case len(conflicts) > 0:
				c.askOverwriteRemote(title, conflicts, len(list), func(skip map[string]bool, ok bool) {
					if ok {
						start(skip)
					}
				})
			default:
				start(nil)
			}
		})
	}()
}

// expandCross resolves the marked items into objects, and the folder markers
// among them, which a move removes at the end.
func expandCross(ctx context.Context, items []copyMoveItem, src *model.Model, srcBucket *model.Object, srcPrefix, dstPrefix string) (list []ops.CrossItem, markers []string, err error) {
	for _, it := range items {
		if !it.isFolder {
			list = append(list, ops.CrossItem{SrcKey: it.srcKey, DstKey: crossDstKey(srcPrefix, dstPrefix, it.srcKey), Size: it.size})
			continue
		}
		objs, err := src.ListObjects(ctx, it.srcKey, srcBucket)
		if err != nil {
			return nil, nil, fmt.Errorf("listing %s: %w", it.srcKey, err)
		}
		for _, o := range objs {
			key := aws.ToString(o.Key)
			switch {
			case key == "":
			case strings.HasSuffix(key, "/"):
				markers = append(markers, key)
			default:
				list = append(list, ops.CrossItem{SrcKey: key, DstKey: crossDstKey(srcPrefix, dstPrefix, key), Size: aws.ToInt64(o.Size)})
			}
		}
	}
	return list, markers, nil
}

// escapeCloses is the shared Esc handler for one-off forms. It takes the
// layer by pointer-to-pointer because the handler is installed before the
// layer exists — the form has to be built to be pushed.
func escapeCloses(lay **shell.Layer) func(event *tcell.EventKey) *tcell.EventKey {
	return func(event *tcell.EventKey) *tcell.EventKey {
		if event.Key() == tcell.KeyEsc {
			(*lay).Close()
			return nil
		}
		return event
	}
}
