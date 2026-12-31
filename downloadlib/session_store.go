package downloadlib

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// savedSession is the on-disk form of a cached media-user-token.
type savedSession struct {
	MediaUserToken string    `json:"media_user_token"`
	Storefront     string    `json:"storefront,omitempty"`
	SavedAt        time.Time `json:"saved_at"`
}

// DefaultSessionPath returns the path where the signed-in session is cached:
// session.json in the user's configuration directory
// (~/Library/Application Support/appledl on macOS).
func DefaultSessionPath() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "appledl", "session.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "appledl", "session.json")
}

// LoadSession reads a media-user-token saved by SaveSession. ok is false when
// the file is missing, unreadable, or holds no token.
func LoadSession(path string) (token string, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var s savedSession
	if err := json.Unmarshal(data, &s); err != nil {
		return "", false
	}
	token = strings.TrimSpace(s.MediaUserToken)
	return token, token != ""
}

// SaveSession stores s's media-user-token at path, readable only by the user
// (mode 0600), replacing any previous file atomically.
func SaveSession(path string, s *Session) error {
	if s == nil || s.MediaUserToken == "" {
		return errors.New("session has no media-user-token")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create session directory: %w", err)
	}
	data, err := json.MarshalIndent(savedSession{
		MediaUserToken: s.MediaUserToken,
		Storefront:     s.Storefront,
		SavedAt:        time.Now().UTC(),
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode session: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("save session: %w", err)
	}
	return nil
}
