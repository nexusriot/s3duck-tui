package controller

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
	"github.com/nexusriot/s3duck-tui/internal/profile"
	"github.com/nexusriot/s3duck-tui/internal/ui/shell"
	"github.com/nexusriot/s3duck-tui/internal/ui/widgets"
)

func TestConnectionRoundTrip(t *testing.T) {
	want := widgets.ConnectionOptions{
		Proxy: "socks5://p:1080", CABundle: "/ca.pem", Addressing: "virtual",
		RequestPayer: true, DualStack: true, Accelerate: true, SecretIn: string(profile.SecretInConfig),
	}
	p := &cfg.Config{Name: "p"}
	applyConnectionToConfig(p, want)
	if got := connectionFromConfig(p); got != want {
		t.Errorf("round trip changed the options:\n got %+v\nwant %+v", got, want)
	}
	// Through the widgets too, where a mislabelled row would read as blank.
	v := widgets.NewView()
	form := v.NewConnectionForm("p", want, model.AddressingOptions(), secretSourceLabels())
	if got := readConnectionForm(form, model.AddressingOptions(), secretSourceLabels()); got != want {
		t.Errorf("the form changed the options:\n got %+v\nwant %+v", got, want)
	}
	// Nothing chosen, nothing written.
	p = &cfg.Config{}
	applyConnectionToConfig(p, widgets.ConnectionOptions{Addressing: model.AddressingAuto})
	if p.Addressing != "" {
		t.Errorf("addressing auto was stored as %q", p.Addressing)
	}
}

func TestConnectionSummaryHidesTheProxyPassword(t *testing.T) {
	p := &cfg.Config{BaseUrl: "https://s3.lan", Proxy: "http://u:hunter2@proxy:3128", RequestPayer: true}
	s := connectionSummary(p)
	if strings.Contains(s, "hunter2") || !strings.Contains(s, "proxy:3128") || !strings.Contains(s, "requester pays") {
		t.Errorf("summary = %q", s)
	}
	for _, f := range exportFormats {
		if out := exportProfile(p, f); strings.Contains(out, "hunter2") || !strings.Contains(out, "proxy:3128") {
			t.Errorf("%s export:\n%s", f, out)
		}
	}
	p = &cfg.Config{BaseUrl: "https://s3.lan", Proxy: "none"}
	if s := connectionSummary(p); s != "no proxy" {
		t.Errorf("summary = %q", s)
	}
}

func TestExportsCarryConnectionOptions(t *testing.T) {
	p := minioProfile()
	p.IgnoreSsl, p.CABundle, p.Addressing, p.RequestPayer = false, "/etc/ca.pem", "virtual", true
	for f, want := range map[exportFormat][]string{
		exportAWS:    {"ca_bundle = /etc/ca.pem", "addressing_style = virtual", "--request-payer requester"},
		exportMC:     {"--path off", "/etc/ca.pem into ~/.mc/certs/CAs", "requester-pays"},
		exportRclone: {"force_path_style = false", "--ca-cert /etc/ca.pem", "requester_pays = true"},
	} {
		out := exportProfile(p, f)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s export lacks %q:\n%s", f, w, out)
			}
		}
	}
	aws := &cfg.Config{Name: "a", DualStack: true, Accelerate: true}
	if out := exportProfile(aws, exportAWS); !strings.Contains(out, "s3 =\n  use_dualstack_endpoint = true\n  use_accelerate_endpoint = true\n") {
		t.Errorf("AWS export:\n%s", out)
	}
}

// memStore is a keyring in memory.
type memStore map[string]string

func (s memStore) Get(_ context.Context, p string) (string, error) {
	if v, ok := s[p]; ok {
		return v, nil
	}
	return "", profile.ErrNoSecret
}
func (s memStore) Set(_ context.Context, p, v string) error { s[p] = v; return nil }
func (s memStore) Delete(_ context.Context, p string) error {
	delete(s, p)
	return nil
}

// Moving a key into the keyring takes it out of the file, in one save.
func TestSaveConnectionMovesTheKeyOutOfTheFile(t *testing.T) {
	c := newTestController()
	c.view = widgets.NewView()
	c.shell = shell.New(c.view.App, c.view.Pages)
	c.view.App.SetScreen(tcell.NewSimulationScreen("UTF-8"))
	go func() { _ = c.view.App.Run() }()
	c.shell.Start()
	defer c.view.App.Stop()
	st := memStore{}
	c.keyring = func() (profile.Store, error) { return st, nil }
	file := filepath.Join(t.TempDir(), "config.json")
	conf := &cfg.Config{Name: "prod", AccessKey: "AK", SecretKey: "s3cr3t-value"}
	c.params = &cfg.Params{FileName: file, Config: []*cfg.Config{conf}}

	done := make(chan struct{})
	opts := connectionFromConfig(conf)
	opts.SecretIn = string(profile.SecretInKeyring)
	c.view.App.QueueUpdate(func() {
		c.saveConnection(0, conf, *conf, opts, func() { close(done) })
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the profile was never saved")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "s3cr3t-value") || !strings.Contains(string(data), `"secret_store":"keyring"`) {
		t.Errorf("config after the move: %s", data)
	}
	if st["prod"] != "s3cr3t-value" {
		t.Errorf("keyring = %v", st)
	}
}
