// Package flows is the glue between an ops.Operation and the terminal: the one
// place that knows about both.
//
// Everything tview-shaped that used to be copy-pasted into runDownload,
// runUpload, runCopyOrMove and runSync lives here once — the confirmation, the
// job registration, the Background/Cancel progress modal, the throttle, the
// summary with its Retry and Export buttons. An operation supplies a
// Descriptor and a Result; it never sees a widget.
package flows

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/rivo/tview"

	"github.com/nexusriot/s3duck-tui/internal/jobs"
	"github.com/nexusriot/s3duck-tui/internal/ops"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
)

// drawEvery throttles progress redraws. The UI queue is shared with everything
// else that draws; a redraw per callback would flood it on a fast endpoint.
const drawEvery = 100 * time.Millisecond

// Runner drives operations. One per application.
type Runner struct {
	Shell *shell.Shell
	Queue *jobs.Queue

	// Confirm shows a yes/no question and calls onYes if the user agrees. It
	// is supplied by the controller, which owns the confirmation widget.
	Confirm func(text string, onYes func())
	// AskOverwrite renders an ops.Question and delivers the answer. It must
	// not block the UI goroutine: it is called from the operation's goroutine
	// and is expected to push a modal through the shell and wait on a reply.
	AskOverwrite func(path string) ops.Answer
	// Log appends to the activity log.
	Log func(format string, args ...any)
	// Done is called after an operation finishes, on the UI goroutine, so the
	// listing can refresh.
	Done func()
	// ExportFailures writes a failure report and returns where it landed.
	ExportFailures func(name string, failures []ops.Failure) (string, error)
	// CopyText puts the report on the clipboard, reporting whether it could.
	CopyText func(string) error
}

// Start runs op: confirm (if it asks for one), then register a job, show
// progress, and report.
//
// Must be called on the UI goroutine.
func (r *Runner) Start(op ops.Operation) {
	d := op.Describe()
	if d.ConfirmText == "" {
		r.launch(op, d)
		return
	}
	r.Confirm(d.ConfirmText, func() { r.launch(op, d) })
}

func (r *Runner) launch(op ops.Operation, d ops.Descriptor) {
	ctx, cancel := context.WithCancel(context.Background())
	job := r.Queue.Add(string(d.Kind), d.Title, d.TotalBytes, d.TotalItems, cancel)

	var lay *shell.Layer
	progress := tview.NewModal().
		SetText(tview.Escape(fmt.Sprintf("Starting %s...\n", strings.ToLower(heading(d))))).
		AddButtons([]string{"Background", "Cancel"})
	progress.SetDoneFunc(func(_ int, label string) {
		switch label {
		case "Background":
			// Detach the modal; the operation keeps running and reports into
			// the job (watch it in the transfers panel).
			job.SetBackgrounded()
			lay.Close()
		default:
			// Signal only. The workers drain and the summary turns this same
			// modal into the report, so closing the layer here would leave the
			// summary focusing a detached modal.
			cancel()
			progress.SetText("Canceling, please wait...")
		}
	})
	lay = r.Shell.Push(progress)

	rep := &uiReporter{
		runner:   r,
		job:      job,
		layer:    lay,
		modal:    progress,
		desc:     d,
		started:  time.Now(),
		ctxIsOff: ctx.Done(),
	}

	go func() {
		defer cancel()
		res := op.Run(ctx, rep)
		r.Shell.Do(func() {
			// Finish runs here, on the UI goroutine, so it is serialised with
			// the Background button. Called from this goroutine, a Background
			// press landing between it and this closure got neither the
			// summary (the modal was gone) nor the notice and bell (Finish
			// had already seen a foreground job).
			job.SetNote(res.Paused)
			r.Queue.Finish(job, res.Canceled, res.Failed())
			if job.IsBackgrounded() || !lay.IsOpen() {
				// A Background press racing completion already took the modal
				// down; mutating a detached one routes keys into an invisible
				// widget.
				r.logFailures(d, res)
				r.finished(d)
				return
			}
			r.showSummary(lay, progress, d, res)
		})
	}()
}

// logFailures records a backgrounded operation's failures in the activity log.
// With no summary on screen its Retry and Export buttons never appear, so the
// log is the only place the list survives the run.
func (r *Runner) logFailures(d ops.Descriptor, res ops.Result) {
	if r.Log == nil || res.Failed() == 0 {
		return
	}
	const maxLogged = 200
	for i, f := range res.Failures {
		if i == maxLogged {
			r.Log("%s: ...and %d more failure(s)", d.Kind, res.Failed()-maxLogged)
			break
		}
		r.Log("%s failed: %s", d.Kind, f)
	}
}

// showSummary turns the progress modal into the report. Runs on the UI
// goroutine.
func (r *Runner) showSummary(lay *shell.Layer, modal *tview.Modal, d ops.Descriptor, res ops.Result) {
	report := SummaryText(d, res)

	buttons := []string{"Done", "Copy report"}
	if res.Retry != nil {
		buttons = append(buttons, fmt.Sprintf("Retry failed (%d)", res.Failed()))
	}
	if res.Failed() > 0 {
		buttons = append(buttons, "Export list")
	}

	modal.ClearButtons()
	// Escaped here and in every SetText below: these modals name object keys
	// (failures, files in flight), and a Modal parses colour tags, so a key
	// like "logs/[draft]/x" lost its middle in the report meant to name it.
	modal.SetText(tview.Escape(report))
	modal.AddButtons(buttons)
	// The summary reuses the progress modal, whose focused button index
	// survives ClearButtons: after pressing Cancel (the second button), Enter
	// on the summary pressed its second one — Copy report — instead of Done.
	modal.SetFocus(0)
	modal.SetDoneFunc(func(_ int, label string) {
		switch {
		case label == "Copy report":
			if r.CopyText == nil {
				return
			}
			// Said on the modal either way: a silent button that may or may
			// not have done anything is the same as one that did nothing.
			if err := r.CopyText(report); err != nil {
				modal.SetText(tview.Escape(report + "\nCopy failed: " + err.Error()))
				return
			}
			modal.SetText(tview.Escape(report + "\nCopied to the clipboard."))
		case strings.HasPrefix(label, "Retry failed"):
			lay.Close()
			// Inline, not in a goroutine: Start builds widgets and must run on
			// the UI goroutine, which this handler already is.
			r.Start(res.Retry)
		case label == "Export list":
			if r.ExportFailures == nil {
				return
			}
			path, err := r.ExportFailures(string(d.Kind), res.Failures)
			if err != nil {
				modal.SetText(tview.Escape(report + "\nExport failed: " + err.Error()))
				return
			}
			// Keep the report on screen: the user may still want Retry.
			modal.SetText(tview.Escape(report + "\nWritten to " + path))
		default:
			lay.Close()
			r.finished(d)
		}
	})
	// Only take focus from the top of the stack. A dialog that opened over
	// this one while the job ran (an overwrite question, an error toast) still
	// has the user's attention, and focusing the hidden summary routed their
	// next Enter to its Done button instead. When the layers above close,
	// focus comes down to this one by itself.
	if r.Shell.IsTop(lay) {
		r.Shell.Focus(modal)
	}
}

// finished runs the post-operation refresh, for the operations that ask for
// one. A download and a remote→local sync do not: re-listing would cost a
// network round trip to show exactly what is already on screen.
func (r *Runner) finished(d ops.Descriptor) {
	if d.RefreshAfter && r.Done != nil {
		r.Done()
	}
}

// SummaryText renders an operation's outcome. Pure, so the arithmetic and the
// wording are testable without a terminal.
func SummaryText(d ops.Descriptor, res ops.Result) string {
	var b strings.Builder
	head := heading(d)
	// A cancel that lands after the last unit finished stopped nothing: the
	// files are all in place, and "canceled" would send the user looking for
	// a partial that is not there (or deleting a complete one).
	allDone := d.TotalItems > 0 && res.Failed() == 0 && res.Done+res.Skipped >= d.TotalItems
	if res.Canceled && allDone {
		fmt.Fprintf(&b, "%s complete — it had finished before the cancel took effect.\n\n", head)
	} else if res.Canceled {
		fmt.Fprintf(&b, "%s canceled.\n\n", head)
	} else if res.Failed() > 0 {
		fmt.Fprintf(&b, "%s finished with errors.\n\n", head)
	} else {
		fmt.Fprintf(&b, "%s complete.\n\n", head)
	}

	done := d.DoneLabel
	if done == "" {
		done = "Done"
	}
	fmt.Fprintf(&b, "%s: %d of %d\n", done, res.Done, d.TotalItems)
	if res.Skipped > 0 {
		fmt.Fprintf(&b, "Skipped: %d\n", res.Skipped)
	}
	if res.Overwritten > 0 {
		fmt.Fprintf(&b, "Overwritten: %d\n", res.Overwritten)
	}
	if res.Failed() > 0 {
		fmt.Fprintf(&b, "Failed: %d\n", res.Failed())
	}
	if res.Objects > 0 {
		// An item can be a whole folder, so "3 of 3 done" alone would hide
		// how much actually moved.
		fmt.Fprintf(&b, "Objects written: %d\n", res.Objects)
	}
	if !d.ServerSide {
		fmt.Fprintf(&b, "Transferred: %s\n", humanize.IBytes(uint64(res.Bytes)))
	}
	if res.Note != "" {
		fmt.Fprintf(&b, "%s\n", res.Note)
	}
	if res.Verified > 0 || res.Unverified > 0 {
		fmt.Fprintf(&b, "Verified: %d", res.Verified)
		if res.Unverified > 0 {
			fmt.Fprintf(&b, " (%d not verifiable)", res.Unverified)
		}
		b.WriteString("\n")
	}

	const maxListed = 8
	for i, f := range res.Failures {
		if i == maxListed {
			fmt.Fprintf(&b, "  ...and %d more\n", len(res.Failures)-maxListed)
			break
		}
		fmt.Fprintf(&b, "  - %s\n", f)
	}

	b.WriteString("\nPress Done to return.")
	return b.String()
}

// heading is what an operation is called in its report.
func heading(d ops.Descriptor) string {
	if d.Name != "" {
		return d.Name
	}
	return titleCase(string(d.Kind))
}

// titleCase upper-cases the first letter. The kinds are ASCII words, so this
// needs none of the machinery strings.Title was deprecated for.
func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// uiReporter is the bridge an operation reports through. It is the only part of
// this that an operation touches, and it hands back values rather than widgets.
type uiReporter struct {
	runner  *Runner
	job     *jobs.Job
	layer   *shell.Layer
	modal   *tview.Modal
	desc    ops.Descriptor
	started time.Time

	ctxIsOff <-chan struct{}

	mu       sync.Mutex
	lastDraw time.Time
	// anchored records that started has been moved to the first byte-phase
	// sample (see Progress).
	anchored bool
}

// Queued implements ops.QueueReporter: the job shows "queued" while it waits
// for a transfer slot, and the modal says why nothing is moving.
func (u *uiReporter) Queued(waiting bool) {
	if !waiting {
		u.job.SetStatus(jobs.Running)
		return
	}
	u.job.SetStatus(jobs.Queued)
	if u.job.IsBackgrounded() {
		return
	}
	text := fmt.Sprintf("%s queued\n\nWaiting for a transfer slot — at most %d run at once.\n", titleCase(string(u.desc.Kind)), u.runner.Queue.Slots())
	u.runner.Shell.Do(func() { u.modal.SetText(tview.Escape(text)) })
}

func (u *uiReporter) Progress(p ops.Progress) {
	u.job.SetProgress(p.Bytes, p.Items)
	if p.TotalBytes > 0 || p.TotalItems > 0 {
		u.job.SetTotals(p.TotalBytes, p.TotalItems)
	}
	if u.job.IsBackgrounded() {
		return
	}
	select {
	case <-u.ctxIsOff:
		return // cancelling; the modal is showing "Canceling, please wait..."
	default:
	}

	u.mu.Lock()
	// The rate and ETA are measured from the first byte-phase sample, not
	// from launch: time spent answering overwrite prompts or queued behind
	// other transfers is not transfer time, and counting it showed a fraction
	// of the real rate and an ETA many times too long.
	if p.Phase == "" && !u.anchored {
		u.anchored = true
		u.started = time.Now()
	}
	started := u.started
	if time.Since(u.lastDraw) < drawEvery {
		u.mu.Unlock()
		return
	}
	u.lastDraw = time.Now()
	u.mu.Unlock()

	text := ProgressText(u.desc, p, time.Since(started))
	u.runner.Shell.Do(func() { u.modal.SetText(tview.Escape(text)) })
}

func (u *uiReporter) Ask(q ops.Question) ops.Answer {
	if u.runner.AskOverwrite == nil {
		return ops.AnswerCancel
	}
	return u.runner.AskOverwrite(q.Path)
}

func (u *uiReporter) Log(format string, args ...any) {
	if u.runner.Log != nil {
		u.runner.Log(format, args...)
	}
}

// ProgressText renders one progress sample. Pure, so the percentage and the
// ETA can be tested without a terminal.
func ProgressText(d ops.Descriptor, p ops.Progress, elapsed time.Duration) string {
	if p.Phase != "" {
		return fmt.Sprintf("%s: %s\n%d / %d", strings.ToLower(heading(d)), p.Phase, p.Items, p.TotalItems)
	}
	active := strings.Join(p.Active, "  ")
	const maxActive = 50
	if r := []rune(active); len(r) > maxActive {
		active = string(r[:maxActive-3]) + "..."
	}
	if active == "" {
		active = "starting..."
	}

	// A server-side operation moves no bytes through this process: all it can
	// report is how many objects the server has acknowledged, so the gauge
	// counts those instead of pretending to a byte rate it cannot measure.
	if p.ByObject {
		return fmt.Sprintf("%s\n%d / %d object(s)\n%s\n\n%s",
			heading(d),
			p.Items, p.TotalItems,
			ObjRateETA(p.Items, p.TotalItems, elapsed),
			active)
	}

	pct := 0.0
	if p.TotalBytes > 0 {
		pct = float64(p.Bytes) / float64(p.TotalBytes) * 100
	}
	return fmt.Sprintf("%s\n%d / %d done\n%s / %s (%.1f%%)\n%s\n\n%s",
		heading(d),
		p.Items, p.TotalItems,
		humanize.IBytes(uint64(p.Bytes)), humanize.IBytes(uint64(p.TotalBytes)), pct,
		ByteRateETA(p.Bytes, p.TotalBytes, elapsed),
		active)
}
