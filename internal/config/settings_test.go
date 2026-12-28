package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if s, err := LoadSettings(path); err != nil || s != (Settings{}) {
		t.Errorf("no file: %+v %v", s, err)
	}
	for body, want := range map[string]Settings{
		`{"mouse":true,"follow_seconds":5}`: {Mouse: true, FollowSeconds: 5},
		`{}`:                                {},
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := LoadSettings(path); err != nil || s != want {
			t.Errorf("%s: %+v %v", body, s, err)
		}
	}
	for _, bad := range []string{`{"mouse":`, `{"follow_seconds":0.01}`, `{"follow_seconds":-1}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := LoadSettings(path); err == nil || s.FollowSeconds != 0 {
			t.Errorf("%s: %+v %v", bad, s, err)
		}
	}
}
