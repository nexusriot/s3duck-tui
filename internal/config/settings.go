package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Settings are the app's own preferences (settings.json), as opposed to a
// profile's. The zero value is the default behaviour.
type Settings struct {
	// Mouse turns mouse support on. Off by default: it takes over the
	// terminal's own text selection.
	Mouse bool `json:"mouse,omitempty"`
	// FollowSeconds is how often the preview looks for new text while it
	// follows an object. 0 means the default.
	FollowSeconds float64 `json:"follow_seconds,omitempty"`
}

// SettingsPath is the settings file inside the config directory.
func SettingsPath(homeDir string) string {
	return filepath.Join(homeDir, configFolder, configDirName, "settings.json")
}

// LoadSettings reads the settings file. No file is the defaults; a broken one
// is the defaults and an error to show.
func LoadSettings(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, err
	}
	var s Settings
	if err := json.Unmarshal(data, &s); err != nil {
		return Settings{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if s.FollowSeconds != 0 && s.FollowSeconds < 0.5 {
		s.FollowSeconds = 0
		return s, fmt.Errorf("%s: follow_seconds must be 0.5 or more", filepath.Base(path))
	}
	return s, nil
}
