package controller

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/syncer"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

// Saved sync jobs: the sync form's answers under a name, per profile
// (config.json's sync_jobs), re-run from here, the palette, or the command
// line with 's3duck-tui sync --job NAME'. A job is always previewed in the
// TUI before it applies, as the form is.

const fieldJobName = "Job name"

// defaultJobName suggests a name for a spec: the last path element of the
// local side (or the remote prefix), then the direction.
func defaultJobName(spec syncer.Spec) string {
	base := ""
	switch {
	case spec.LocalDir != "":
		base = filepath.Base(spec.LocalDir)
	case spec.SrcPrefix != "":
		base = filepath.Base(strings.TrimSuffix(spec.SrcPrefix, "/"))
	case spec.SrcBucket != nil && spec.SrcBucket.Key != nil:
		base = *spec.SrcBucket.Key
	}
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "sync"
	}
	return base + "-" + spec.Dir.Name()
}

// saveSyncJob asks for a name and stores spec as a job of the open profile.
// A job of the same name is replaced after a confirmation.
func (c *Controller) saveSyncJob(spec syncer.Spec) {
	if c.activeConfig == nil {
		return
	}
	var lay *shell.Layer
	form := tview.NewForm()
	form.SetBorder(true).SetTitle(" Save sync job ")
	form.AddInputField(fieldJobName, defaultJobName(spec), 50, nil, nil)
	form.AddButton("Save", func() {
		name := strings.TrimSpace(form.GetFormItemByLabel(fieldJobName).(*tview.InputField).GetText())
		if name == "" {
			c.error("Sync job", fmt.Errorf("a job needs a name"))
			return
		}
		job := syncer.Job(name, spec)
		save := func() {
			if err := c.putSyncJob(job); err != nil {
				c.error("Sync job", err)
				return
			}
			lay.Close()
			c.queue.SetNotice(fmt.Sprintf(" sync job %q saved — , j runs it; or: s3duck-tui sync -p %s --job %s ",
				name, shellWord(c.activeConfig.Name), shellWord(name)))
		}
		if _, exists := syncer.FindJob(c.activeConfig.SyncJobs, name); exists {
			c.confirmThen(fmt.Sprintf("Replace the sync job %q?", name), save)
			return
		}
		save()
	})
	form.AddButton("Cancel", func() { lay.Close() })
	form.SetInputCapture(escapeCloses(&lay))
	lay = c.pushModal(form, 70, 7)
	c.view.App.SetFocus(form)
}

// shellWord quotes s for a command line when it needs it.
func shellWord(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t'\"\\$`!*?[]{}()<>|&;#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// putSyncJob stores job in the open profile and writes the config. The
// in-memory list changes only if the write succeeded.
func (c *Controller) putSyncJob(job cfg.SyncJob) error {
	old := c.activeConfig.SyncJobs
	c.activeConfig.SyncJobs, _ = syncer.PutJob(old, job)
	if err := c.params.WriteConfig(); err != nil {
		c.activeConfig.SyncJobs = old
		return err
	}
	return nil
}

// removeSyncJob drops the job called name and writes the config.
func (c *Controller) removeSyncJob(name string) error {
	old := c.activeConfig.SyncJobs
	var next []cfg.SyncJob
	for _, j := range old {
		if j.Name != name {
			next = append(next, j)
		}
	}
	c.activeConfig.SyncJobs = next
	if err := c.params.WriteConfig(); err != nil {
		c.activeConfig.SyncJobs = old
		return err
	}
	return nil
}

// SyncJobs lists the open profile's saved sync jobs: Enter previews one (and
// offers Apply, as the form does), Del removes it.
func (c *Controller) SyncJobs() {
	if c.activeConfig == nil {
		return
	}
	if len(c.activeConfig.SyncJobs) == 0 {
		c.error("Sync jobs", fmt.Errorf("no saved sync jobs for this profile yet.\n\nOpen the sync form (Ctrl+E), fill it in, and press Save job…"))
		return
	}
	var lay *shell.Layer
	list := tview.NewList()
	list.SetSelectedBackgroundColor(tcell.ColorBlue)
	list.SetSelectedTextColor(tcell.ColorWhite)
	list.SetBorder(true).SetTitle(" Sync jobs — Enter: preview · Del: remove · Esc: close ")
	fill := func() {
		list.Clear()
		for _, j := range c.activeConfig.SyncJobs {
			extra := j.Direction
			if j.Delete {
				extra += ", deletes"
			}
			if j.Checksum {
				extra += ", checksums"
			}
			list.AddItem(tview.Escape(j.Name)+"  [gray]"+tview.Escape(extra)+"[-]", tview.Escape(syncer.JobLine(j)), 0, nil)
		}
	}
	fill()
	jobAt := func(i int) (cfg.SyncJob, bool) {
		if i < 0 || i >= len(c.activeConfig.SyncJobs) {
			return cfg.SyncJob{}, false
		}
		return c.activeConfig.SyncJobs[i], true
	}
	list.SetSelectedFunc(func(i int, _, _ string, _ rune) {
		if j, ok := jobAt(i); ok {
			lay.Close()
			c.RunSyncJob(j.Name)
		}
	})
	list.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		switch ev.Key() {
		case tcell.KeyEsc:
			lay.Close()
			return nil
		case tcell.KeyDelete:
			j, ok := jobAt(list.GetCurrentItem())
			if !ok {
				return nil
			}
			c.confirmThen(fmt.Sprintf("Remove the sync job %q? (Nothing is deleted from either side.)", j.Name), func() {
				if err := c.removeSyncJob(j.Name); err != nil {
					c.error("Sync jobs", err)
					return
				}
				if len(c.activeConfig.SyncJobs) == 0 {
					lay.Close()
					return
				}
				fill()
			})
			return nil
		}
		return ev
	})
	lay = c.pushModalClamped(list, 96, 2*len(c.activeConfig.SyncJobs)+2)
}

// RunSyncJob previews the saved job called name. The client is pointed at the
// job's bucket first, as entering it in the browser would, so a job for a
// bucket in another region than the one on screen still lists.
func (c *Controller) RunSyncJob(name string) {
	if c.activeConfig == nil {
		return
	}
	job, ok := syncer.FindJob(c.activeConfig.SyncJobs, name)
	if !ok {
		c.error("Sync job", fmt.Errorf("no sync job named %q", name))
		return
	}
	spec, err := syncer.JobSpec(job, c.params.HomeDir, c.trashPrefix())
	if err != nil {
		c.error("Sync job "+name, err)
		return
	}
	if b := c.pane().Bucket(); b != nil && b.Key != nil && *b.Key == job.Bucket {
		c.previewSpec(spec)
		return
	}
	mdl := c.model
	go func() {
		bucket := job.Bucket
		if err := mdl.RefreshClient(&bucket); err != nil {
			c.error("Failed to resolve bucket region", err)
		}
		c.shell.Do(func() {
			if c.model != mdl || !c.browsing {
				return
			}
			c.previewSpec(spec)
		})
	}()
}
