package controller

import (
	"context"
	"fmt"
	"strings"

	"github.com/rivo/tview"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/profile"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/ui/widgets"
)

// The connection form: how requests reach the endpoint (proxy, private CA,
// addressing, AWS's endpoint variants, requester pays) and where the secret
// key is kept. A form of its own, opened from the options form, because tview
// forms do not scroll and that one already fills a small terminal.

// openKeyring is the store the profile forms use; tests replace it.
func (c *Controller) openKeyring() (profile.Store, error) {
	if c.keyring != nil {
		return c.keyring()
	}
	return profile.Keyring()
}

// withKeyring runs work off the UI goroutine, since the store may stop to ask
// for a password, and then runs next on it. work's error is shown and next is
// skipped.
func (c *Controller) withKeyring(text string, work func(ctx context.Context) error, next func()) {
	lay, _, ctx, cancel := c.cancellableWait(text)
	go func() {
		defer cancel()
		err := work(ctx)
		canceled := ctx.Err() != nil
		c.shell.Do(func() {
			lay.Close()
			switch {
			case err != nil && canceled:
			case err != nil:
				c.error("Secret key", err)
			default:
				next()
			}
		})
	}()
}

// connectionFromConfig projects a stored profile into the form's value.
func connectionFromConfig(p *cfg.Config) widgets.ConnectionOptions {
	return widgets.ConnectionOptions{
		Proxy:        p.Proxy,
		CABundle:     p.CABundle,
		Addressing:   p.Addressing,
		RequestPayer: p.RequestPayer,
		DualStack:    p.DualStack,
		Accelerate:   p.Accelerate,
		SecretIn:     string(profile.SecretSourceOf(p)),
		SecretCmd:    p.SecretCmd,
	}
}

// applyConnectionToConfig writes the form's value back, all but the secret's
// place, which profile.PrepareSecret works out.
func applyConnectionToConfig(p *cfg.Config, o widgets.ConnectionOptions) {
	p.Proxy = strings.TrimSpace(o.Proxy)
	p.CABundle = strings.TrimSpace(o.CABundle)
	p.Addressing = o.Addressing
	if p.Addressing == model.AddressingAuto {
		p.Addressing = "" // the default is not written out
	}
	p.RequestPayer = o.RequestPayer
	p.DualStack = o.DualStack
	p.Accelerate = o.Accelerate
}

func secretSourceLabels() []string {
	var out []string
	for _, s := range profile.SecretSources() {
		out = append(out, string(s))
	}
	return out
}

// editConnection opens the connection form for the profile at row idx.
func (c *Controller) editConnection(idx int) {
	conf := c.configAt(idx)
	if conf == nil {
		return
	}
	var lay *shell.Layer
	addressing, sources := model.AddressingOptions(), secretSourceLabels()
	form := c.view.NewConnectionForm(conf.Name, connectionFromConfig(conf), addressing, sources)
	form.AddButton("Save", func() {
		opts := readConnectionForm(form, addressing, sources)
		next := *conf
		applyConnectionToConfig(&next, opts)
		// Everything that can be checked without a request is, so that the
		// message names the field; the form stays open with what was typed.
		if err := modelConfigFor(&next).ValidateConnection(); err != nil {
			c.error("Connection", err)
			return
		}
		c.saveConnection(idx, conf, next, opts, func() { lay.Close() })
	})
	form.AddButton("Cancel", func() { lay.Close() })
	form.SetInputCapture(escapeCloses(&lay))
	lay = c.pushModalClamped(form, 76, widgets.ConnectionFormHeight)
	c.view.App.SetFocus(form)
}

// saveConnection stores next as conf's new value, moving the secret key first
// if its place changed. done closes the form, once the config is saved.
func (c *Controller) saveConnection(idx int, conf *cfg.Config, next cfg.Config, opts widgets.ConnectionOptions, done func()) {
	from, to := profile.SecretSourceOf(conf), profile.SecretSource(opts.SecretIn)
	save := func() {
		prev := *conf
		*conf = next
		if err := c.params.WriteConfig(); err != nil {
			*conf = prev
			c.error("Could not save the profile", err)
			return
		}
		done()
		c.logActivity("profile %s connection updated (%s)", conf.Name, connectionSummary(conf))
		c.fillConfigData()
		c.view.List.SetCurrentItem(idx)
		c.fillConfigDetails(conf.Name)
		c.success("Connection saved")
		if from == profile.SecretInKeyring && to != from {
			c.dropSecret(conf.Name)
		}
	}
	cmdChanged := to == profile.SecretFromCommand && strings.TrimSpace(opts.SecretCmd) != conf.SecretCmd
	if from == to && !cmdChanged {
		save()
		return
	}
	stored := *conf
	c.withKeyring("Moving the secret key…", func(ctx context.Context) error {
		var st profile.Store
		if from == profile.SecretInKeyring || to == profile.SecretInKeyring {
			var err error
			if st, err = c.openKeyring(); err != nil {
				return err
			}
		}
		edit, err := profile.PrepareSecret(ctx, st, stored, to, opts.SecretCmd)
		if err == nil {
			edit(&next)
		}
		return err
	}, save)
}

// dropSecret removes a key the config no longer points at. Off the UI
// goroutine and after the fact: a key left behind is untidy, not a failure.
func (c *Controller) dropSecret(name string) {
	go func() {
		st, err := c.openKeyring()
		if err == nil {
			err = profile.DropSecret(context.Background(), st, name)
		}
		if err != nil {
			c.error("The old secret key is still in the keyring", err)
		}
	}()
}

// readConnectionForm reads the form back by label.
func readConnectionForm(form *tview.Form, addressing, sources []string) widgets.ConnectionOptions {
	text := func(label string) string {
		f, ok := form.GetFormItemByLabel(label).(*tview.InputField)
		if !ok {
			return ""
		}
		return strings.TrimSpace(f.GetText())
	}
	checked := func(label string) bool {
		f, ok := form.GetFormItemByLabel(label).(*tview.Checkbox)
		return ok && f.IsChecked()
	}
	choice := func(label string, choices []string) string {
		f, ok := form.GetFormItemByLabel(label).(*tview.DropDown)
		if !ok {
			return ""
		}
		i, _ := f.GetCurrentOption()
		if i < 0 || i >= len(choices) {
			return ""
		}
		return choices[i]
	}
	return widgets.ConnectionOptions{
		Proxy:        text(widgets.FieldConnProxy),
		CABundle:     text(widgets.FieldConnCA),
		Addressing:   choice(widgets.FieldConnAddressing, addressing),
		RequestPayer: checked(widgets.FieldConnPayer),
		DualStack:    checked(widgets.FieldConnDualStack),
		Accelerate:   checked(widgets.FieldConnAccelerate),
		SecretIn:     choice(widgets.FieldConnSecretIn, sources),
		SecretCmd:    text(widgets.FieldConnSecretCmd),
	}
}

// connectionSummary lists what differs from a plain connection, "default" when
// nothing does. The proxy is shown without its password.
func connectionSummary(p *cfg.Config) string {
	var parts []string
	mc := modelConfigFor(p)
	switch proxy := mc.ProxyInUse(); {
	case proxy != "" && p.Proxy == "":
		parts = append(parts, "proxy "+proxy+" (from the environment)")
	case proxy != "":
		parts = append(parts, "proxy "+proxy)
	case p.Proxy != "":
		parts = append(parts, "no proxy")
	}
	if p.CABundle != "" {
		parts = append(parts, "CA bundle "+p.CABundle)
	}
	if p.Addressing != "" {
		parts = append(parts, p.Addressing+" addressing")
	}
	if p.RequestPayer {
		parts = append(parts, "requester pays")
	}
	if p.DualStack {
		parts = append(parts, "dual-stack")
	}
	if p.Accelerate {
		parts = append(parts, "accelerated transfers")
	}
	if len(parts) == 0 {
		return "default"
	}
	return strings.Join(parts, ", ")
}

// viaProxy names the proxy a check went through, for its result.
func viaProxy(p *cfg.Config) string {
	if proxy := modelConfigFor(p).ProxyInUse(); proxy != "" {
		return fmt.Sprintf(" (through the proxy %s)", proxy)
	}
	return ""
}
