// Package profile turns a stored profile into a connection, and picks the
// profile a command line names. Both the TUI and the headless subcommands go
// through it, so the two can never disagree on which options a profile
// honours or on how "-p" is resolved.
package profile

import (
	"fmt"
	"strings"

	cfg "github.com/nexusriot/s3duck-tui/internal/config"
	"github.com/nexusriot/s3duck-tui/internal/model"
)

// ModelConfig translates a stored profile into the model's connection
// config. It is the single place that mapping lives, so opening a profile and
// building a second client for a cross-profile copy can't drift on which
// options they honour — the bug that class of duplication produced before was
// a cross-profile copy running unthrottled because only Duck read the cap.
func ModelConfig(p *cfg.Config) model.Config {
	mc := model.NewConfig(
		p.BaseUrl, p.Region, p.AccessKey, p.SecretKey, p.SessionToken,
		!p.IgnoreSsl, p.MaxBytesPerSec)
	mc.AWSProfile = p.AWSProfile
	mc.Anonymous = p.Anonymous
	mc.PublicBuckets = p.PublicBuckets
	mc.Write = model.WriteOptions{
		DetectMime:        !p.NoMimeDetect,
		SSE:               p.SSE,
		SSEKMSKeyID:       p.SSEKMSKeyID,
		ChecksumAlgorithm: p.ChecksumAlgo,
	}
	return mc
}

// Open builds a client for a profile, the same way opening it in the TUI
// would.
func Open(p *cfg.Config) (*model.Model, error) {
	return model.NewModel(ModelConfig(p))
}

// Resolve picks the profile a command line asked for. A name must match
// exactly. With no name, need decides: false means "none was asked for" (nil,
// nil); true means one is required, which the sole configured profile
// satisfies and anything else does not.
func Resolve(profiles []*cfg.Config, name string, need bool) (*cfg.Config, error) {
	if name != "" {
		for _, p := range profiles {
			if p.Name == name {
				return p, nil
			}
		}
		return nil, fmt.Errorf("no profile named %q (configured: %s)", name, NameList(profiles))
	}
	if !need {
		return nil, nil
	}
	switch len(profiles) {
	case 0:
		return nil, fmt.Errorf("no profiles are configured, so there is nothing to open the location with")
	case 1:
		return profiles[0], nil
	default:
		return nil, fmt.Errorf("several profiles are configured; choose one with --profile (%s)", NameList(profiles))
	}
}

// NameList quotes the configured profile names for an error message.
func NameList(profiles []*cfg.Config) string {
	if len(profiles) == 0 {
		return "none"
	}
	names := make([]string, 0, len(profiles))
	for _, p := range profiles {
		names = append(names, fmt.Sprintf("%q", p.Name))
	}
	return strings.Join(names, ", ")
}
