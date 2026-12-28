package profile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
)

// script writes an executable shell script and returns its path.
func script(t *testing.T, name, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCommandProviderReplies(t *testing.T) {
	plain := script(t, "plain", "echo 'top secret'; echo 'note: rotated in May'\n")
	c, err := commandProvider{line: plain, accessKey: "AK", token: "tok"}.Retrieve(context.Background())
	if err != nil || c.AccessKeyID != "AK" || c.SecretAccessKey != "top secret" || c.SessionToken != "tok" || c.CanExpire {
		t.Errorf("plain reply: %+v, %v", c, err)
	}

	own := script(t, "own", `echo '{"access_key":"A1","secret_key":"S1","session_token":"T1","expires":"2030-01-02T03:04:05Z"}'`)
	c, err = commandProvider{line: own, accessKey: "AK", token: "stale"}.Retrieve(context.Background())
	if err != nil || c.AccessKeyID != "A1" || c.SecretAccessKey != "S1" || c.SessionToken != "T1" ||
		!c.CanExpire || !c.Expires.Equal(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("JSON reply: %+v, %v", c, err)
	}

	aws := script(t, "aws", `echo '{"Version":1,"AccessKeyId":"A2","SecretAccessKey":"S2"}'`)
	c, err = commandProvider{line: aws, token: "stale"}.Retrieve(context.Background())
	if err != nil || c.AccessKeyID != "A2" || c.SecretAccessKey != "S2" || c.SessionToken != "" {
		t.Errorf("credential_process reply: %+v, %v", c, err)
	}
}

func TestCommandProviderArgumentsAreNotShellCode(t *testing.T) {
	echo := script(t, "echo", `printf '%s\n' "$1"`)
	c, err := commandProvider{line: echo + ` '$(id); a b'`, accessKey: "AK"}.Retrieve(context.Background())
	if err != nil || c.SecretAccessKey != "$(id); a b" {
		t.Errorf("got %q, %v", c.SecretAccessKey, err)
	}
}

func TestCommandProviderFailures(t *testing.T) {
	for name, tc := range map[string]struct{ line, want string }{
		"exit status": {script(t, "bad", "echo leaked-secret; echo 'vault is sealed' >&2; exit 3\n"), "vault is sealed"},
		"silence":     {script(t, "quiet", "exit 0\n"), "printed nothing"},
		"no secret":   {script(t, "half", `echo '{"access_key":"A"}'`), "no secret_key"},
		"bad expiry":  {script(t, "exp", `echo '{"secret_key":"s","expires":"soon"}'`), "RFC 3339"},
		"not found":   {"/no/such/program", "no such file"},
		"unclosed":    {"pass 'x", "not closed"},
	} {
		_, err := commandProvider{line: tc.line, accessKey: "AK"}.Retrieve(context.Background())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "leaked-secret") {
			t.Errorf("%s: the error quotes the command's output: %v", name, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (commandProvider{line: script(t, "slow", "sleep 20\n"), accessKey: "AK"}).Retrieve(ctx); err == nil {
		t.Error("a command that never answers must fail")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("gave up after %s", d)
	}
}

// fakeStore is a Store in memory.
type fakeStore map[string]string

func (s fakeStore) Get(_ context.Context, p string) (string, error) {
	if v, ok := s[p]; ok {
		return v, nil
	}
	return "", ErrNoSecret
}
func (s fakeStore) Set(_ context.Context, p, v string) error { s[p] = v; return nil }
func (s fakeStore) Delete(_ context.Context, p string) error {
	if _, ok := s[p]; !ok {
		return ErrNoSecret
	}
	delete(s, p)
	return nil
}

func TestPrepareSecretMovesTheKey(t *testing.T) {
	ctx := context.Background()
	st := fakeStore{}
	p := cfg.Config{Name: "prod", AccessKey: "AK", SecretKey: "s3cr3t"}

	edit, err := PrepareSecret(ctx, st, p, SecretInKeyring, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.SecretKey != "s3cr3t" {
		t.Error("the config was changed before it could be saved")
	}
	edit(&p)
	if st["prod"] != "s3cr3t" || p.SecretKey != "" || SecretSourceOf(&p) != SecretInKeyring {
		t.Errorf("after moving to the keyring: store %v, profile %+v", st, p)
	}

	edit, err = PrepareSecret(ctx, st, p, SecretInConfig, "")
	if err != nil {
		t.Fatal(err)
	}
	edit(&p)
	if p.SecretKey != "s3cr3t" || SecretSourceOf(&p) != SecretInConfig {
		t.Errorf("after moving back: %+v", p)
	}
	if st["prod"] == "" {
		t.Error("the stored key must survive until the config is saved")
	}
	if err := DropSecret(ctx, st, "prod"); err != nil || len(st) != 0 {
		t.Errorf("drop: %v, %v", err, st)
	}
	if err := DropSecret(ctx, st, "prod"); err != nil {
		t.Errorf("dropping twice: %v", err)
	}
}

func TestPrepareSecretRefusesWhatWouldLoseTheKey(t *testing.T) {
	ctx := context.Background()
	if _, err := PrepareSecret(ctx, fakeStore{}, cfg.Config{Name: "p"}, SecretInKeyring, ""); err == nil {
		t.Error("there is no key to store")
	}
	p := cfg.Config{Name: "p", AccessKey: "AK", SecretKey: "s"}
	if _, err := PrepareSecret(ctx, fakeStore{}, p, SecretFromCommand, " "); err == nil {
		t.Error("no command given")
	}
	if _, err := PrepareSecret(ctx, fakeStore{}, p, SecretFromCommand, "/no/such/program"); err == nil {
		t.Error("a command that does not run must not replace a working key")
	}
	p.SecretKey, p.SecretStore = "", cfg.SecretStoreKeyring
	if _, err := PrepareSecret(ctx, fakeStore{}, p, SecretInConfig, ""); !errors.Is(err, ErrNoSecret) {
		t.Errorf("an empty keyring entry: %v", err)
	}
}

// The Linux store drives secret-tool; a stand-in records how.
func TestSecretToolStore(t *testing.T) {
	dir := filepath.Dir(script(t, "secret-tool", `
f="$(dirname "$0")/data"
echo "$*" >> "$f.args"
case "$1" in
store) cat > "$f" ;;
lookup) [ -f "$f" ] && cat "$f" || exit 1 ;;
clear) [ -f "$f" ] && rm "$f" || exit 1 ;;
esac
`))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, st := context.Background(), secretTool{}
	if _, err := st.Get(ctx, "a b"); !errors.Is(err, ErrNoSecret) {
		t.Errorf("empty store: %v", err)
	}
	if err := st.Set(ctx, "a b", "s3cr3t/+="); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Get(ctx, "a b"); err != nil || got != "s3cr3t/+=" {
		t.Errorf("Get = %q, %v", got, err)
	}
	if err := st.Delete(ctx, "a b"); err != nil {
		t.Error(err)
	}
	if err := st.Delete(ctx, "a b"); !errors.Is(err, ErrNoSecret) {
		t.Errorf("deleting nothing: %v", err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "data.args"))
	if strings.Contains(string(args), "s3cr3t") {
		t.Errorf("the secret was passed as an argument:\n%s", args)
	}
}

func TestModelConfigCarriesConnectionOptionsAndSecrets(t *testing.T) {
	p := &cfg.Config{Name: "p", BaseUrl: "https://s3.lan", AccessKey: "AK", SecretKey: "s",
		Proxy: "none", CABundle: "/ca.pem", Addressing: "virtual", RequestPayer: true}
	mc := ModelConfig(p)
	if mc.Proxy != "none" || mc.CABundle != "/ca.pem" || mc.Addressing != "virtual" || !mc.RequestPayer || mc.Credentials != nil {
		t.Errorf("%+v", mc)
	}
	p = &cfg.Config{Name: "p", DualStack: true, Accelerate: true, SecretCmd: "pass show s3"}
	mc = ModelConfig(p)
	if !mc.DualStack || !mc.Accelerate || mc.Credentials == nil || !strings.Contains(mc.CredentialSource(), "pass") {
		t.Errorf("%+v, %s", mc, mc.CredentialSource())
	}
	if strings.Contains(mc.CredentialSource(), "show") {
		t.Error("a command's arguments do not belong in the details pane")
	}
	p = &cfg.Config{Name: "p", SecretStore: cfg.SecretStoreKeyring}
	if mc = ModelConfig(p); mc.Credentials == nil || !strings.Contains(mc.CredentialSource(), "keyring") {
		t.Errorf("%s", mc.CredentialSource())
	}
}
