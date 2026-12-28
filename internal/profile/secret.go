package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/usercmd"
)

// Where a profile's secret key lives.
type SecretSource string

const (
	// SecretInConfig is config.json itself, in plain text.
	SecretInConfig SecretSource = "config file"
	// SecretInKeyring is the operating system's credential store.
	SecretInKeyring SecretSource = "OS keyring"
	// SecretFromCommand is whatever the profile's secret_cmd prints.
	SecretFromCommand SecretSource = "command"
)

// SecretSources lists the choices the profile form offers.
func SecretSources() []SecretSource {
	return []SecretSource{SecretInConfig, SecretInKeyring, SecretFromCommand}
}

// SecretSourceOf reports where p's secret key comes from.
func SecretSourceOf(p *cfg.Config) SecretSource {
	switch {
	case p.SecretCmd != "":
		return SecretFromCommand
	case p.SecretStore == cfg.SecretStoreKeyring:
		return SecretInKeyring
	}
	return SecretInConfig
}

// Store keeps secret keys, one per profile name.
type Store interface {
	Get(ctx context.Context, profile string) (string, error)
	Set(ctx context.Context, profile, secret string) error
	Delete(ctx context.Context, profile string) error
}

// ErrNoSecret means the store holds nothing under that name.
var ErrNoSecret = errors.New("no secret key is stored for this profile")

// SecretTimeout bounds one command or keyring call. It is long enough to
// answer an unlock prompt.
const SecretTimeout = 30 * time.Second

// runCommand runs argv without a shell, feeding it stdin, and returns what it
// printed. A failure carries the program's own words; its output is never
// quoted, since that is where the secret would be.
func runCommand(ctx context.Context, argv []string, stdin string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, SecretTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	// A child that outlives the kill while holding the pipe would otherwise
	// keep Run waiting.
	cmd.WaitDelay = time.Second
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("%s did not answer within %s", argv[0], SecretTimeout)
	}
	msg := strings.TrimSpace(stderr.String())
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	if msg != "" {
		return "", fmt.Errorf("%s: %w: %s", argv[0], err, msg)
	}
	return "", fmt.Errorf("%s: %w", argv[0], err)
}

// commandProvider gets the credentials from the user's own command. It is
// wrapped in the SDK's credentials cache, so it runs once, and again only when
// a reply that carried an expiry is about to run out.
type commandProvider struct {
	line      string
	accessKey string
	token     string
}

func (p commandProvider) Retrieve(ctx context.Context) (aws.Credentials, error) {
	argv, err := usercmd.Split(p.line)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("secret_cmd: %w", err)
	}
	if len(argv) == 0 {
		return aws.Credentials{}, errors.New("secret_cmd is empty")
	}
	out, err := runCommand(ctx, argv, "")
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("secret_cmd: %w", err)
	}
	c, err := parseSecretReply(out)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("secret_cmd: %s: %w", argv[0], err)
	}
	if c.AccessKeyID == "" {
		c.AccessKeyID = p.accessKey
		if c.SessionToken == "" {
			c.SessionToken = p.token
		}
	}
	if c.AccessKeyID == "" {
		return aws.Credentials{}, errors.New("secret_cmd gave no access key, and the profile has none")
	}
	c.Source = "s3duck secret_cmd"
	return c, nil
}

// secretReply is a JSON answer: this app's own field names, or the ones an
// AWS credential_process prints.
type secretReply struct {
	AccessKey    string `json:"access_key"`
	SecretKey    string `json:"secret_key"`
	SessionToken string `json:"session_token"`
	Expires      string `json:"expires"`

	AWSAccessKey    string `json:"AccessKeyId"`
	AWSSecretKey    string `json:"SecretAccessKey"`
	AWSSessionToken string `json:"SessionToken"`
	AWSExpires      string `json:"Expiration"`
}

// parseSecretReply reads a command's output: a JSON object, or a first line
// that is the secret key (password managers print notes on the lines after).
func parseSecretReply(out string) (aws.Credentials, error) {
	out = strings.TrimSpace(out)
	if out == "" {
		return aws.Credentials{}, errors.New("printed nothing")
	}
	if !strings.HasPrefix(out, "{") {
		line, _, _ := strings.Cut(out, "\n")
		return aws.Credentials{SecretAccessKey: strings.TrimSpace(line)}, nil
	}
	var r secretReply
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return aws.Credentials{}, errors.New("printed something that starts like JSON but is not")
	}
	first := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	c := aws.Credentials{
		AccessKeyID:     first(r.AccessKey, r.AWSAccessKey),
		SecretAccessKey: first(r.SecretKey, r.AWSSecretKey),
		SessionToken:    first(r.SessionToken, r.AWSSessionToken),
	}
	if c.SecretAccessKey == "" {
		return aws.Credentials{}, errors.New("the JSON reply has no secret_key (or SecretAccessKey)")
	}
	if exp := first(r.Expires, r.AWSExpires); exp != "" {
		t, err := time.Parse(time.RFC3339, exp)
		if err != nil {
			return aws.Credentials{}, fmt.Errorf("expires %q is not an RFC 3339 time", exp)
		}
		c.CanExpire, c.Expires = true, t
	}
	return c, nil
}

// storeProvider reads the secret key from the OS store.
type storeProvider struct {
	open                      func() (Store, error)
	profile, accessKey, token string
}

func (p storeProvider) Retrieve(ctx context.Context) (aws.Credentials, error) {
	st, err := p.open()
	if err != nil {
		return aws.Credentials{}, err
	}
	secret, err := st.Get(ctx, p.profile)
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("keyring: %w", err)
	}
	return aws.Credentials{
		AccessKeyID: p.accessKey, SecretAccessKey: secret, SessionToken: p.token,
		Source: "s3duck keyring",
	}, nil
}

// secretProvider is the credentials provider p's secret source calls for, with
// a description for the details pane; nil when the key is in the config file.
func secretProvider(p *cfg.Config) (aws.CredentialsProvider, string) {
	switch SecretSourceOf(p) {
	case SecretFromCommand:
		name := "secret_cmd"
		if argv, err := usercmd.Split(p.SecretCmd); err == nil && len(argv) > 0 {
			name = argv[0]
		}
		return commandProvider{line: p.SecretCmd, accessKey: p.AccessKey, token: p.SessionToken},
			"secret key from a command (" + name + ")"
	case SecretInKeyring:
		return storeProvider{open: Keyring, profile: p.Name, accessKey: p.AccessKey, token: p.SessionToken},
			"secret key in the OS keyring"
	}
	return nil, ""
}

// PrepareSecret does the part of moving p's secret key to another source that
// can fail or prompt, and returns the config edit that completes it. Nothing
// is removed from where the key was: the caller saves the edited config first,
// and only then calls DropSecret on the old place, so a failure in between
// leaves the key in both rather than in neither.
//
// A command is run once here, because switching to it clears the stored key,
// and a command that does not work would be found out only after that.
func PrepareSecret(ctx context.Context, st Store, p cfg.Config, to SecretSource, line string) (func(*cfg.Config), error) {
	from := SecretSourceOf(&p)
	current := func() (string, error) {
		switch from {
		case SecretInKeyring:
			return st.Get(ctx, p.Name)
		case SecretFromCommand:
			c, err := commandProvider{line: p.SecretCmd, accessKey: "-"}.Retrieve(ctx)
			return c.SecretAccessKey, err
		}
		return p.SecretKey, nil
	}
	switch to {
	case SecretFromCommand:
		line = strings.TrimSpace(line)
		if line == "" {
			return nil, errors.New("the secret key comes from a command, but no command is given")
		}
		if _, err := (commandProvider{line: line, accessKey: p.AccessKey}).Retrieve(ctx); err != nil {
			return nil, err
		}
		return func(c *cfg.Config) { c.SecretCmd, c.SecretStore, c.SecretKey = line, "", "" }, nil
	case SecretInKeyring:
		if from != SecretInKeyring {
			secret, err := current()
			if err != nil {
				return nil, err
			}
			if secret == "" {
				return nil, errors.New("this profile has no secret key to put in the keyring: enter one first (Ctrl+E)")
			}
			if err := st.Set(ctx, p.Name, secret); err != nil {
				return nil, fmt.Errorf("keyring: %w", err)
			}
		}
		return func(c *cfg.Config) { c.SecretCmd, c.SecretStore, c.SecretKey = "", cfg.SecretStoreKeyring, "" }, nil
	default:
		secret, err := current()
		if err != nil {
			return nil, err
		}
		return func(c *cfg.Config) { c.SecretCmd, c.SecretStore, c.SecretKey = "", "", secret }, nil
	}
}

// DropSecret removes a key from the store; one that is not there is fine.
func DropSecret(ctx context.Context, st Store, name string) error {
	if err := st.Delete(ctx, name); err != nil && !errors.Is(err, ErrNoSecret) {
		return fmt.Errorf("keyring: %w", err)
	}
	return nil
}

// CopySecret stores name's key under another name as well, for a profile that
// is being cloned or renamed.
func CopySecret(ctx context.Context, st Store, from, to string) error {
	secret, err := st.Get(ctx, from)
	if err == nil {
		err = st.Set(ctx, to, secret)
	}
	if err != nil {
		return fmt.Errorf("keyring: %w", err)
	}
	return nil
}
