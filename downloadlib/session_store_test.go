package downloadlib

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDefaultSessionPath(t *testing.T) {
	got := DefaultSessionPath()
	want := filepath.Join("appledl", "session.json")
	if len(got) < len(want) || got[len(got)-len(want):] != want {
		t.Errorf("DefaultSessionPath() = %q, want it to end with %q", got, want)
	}
	if !filepath.IsAbs(got) {
		t.Errorf("DefaultSessionPath() = %q, want an absolute path", got)
	}
}

func TestSaveAndLoadSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "session.json")
	if _, ok := LoadSession(path); ok {
		t.Fatal("LoadSession on a missing file = ok, want false")
	}
	sess := &Session{MediaUserToken: "token-123", Storefront: "us"}
	if err := SaveSession(path, sess); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	tok, ok := LoadSession(path)
	if !ok || tok != "token-123" {
		t.Errorf("LoadSession = %q, %v; want token-123", tok, ok)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("session file mode = %o, want 600", perm)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"media_user_token": "token-123"`, `"storefront": "us"`, `"saved_at"`} {
		if !strings.Contains(string(data), field) {
			t.Errorf("saved session JSON missing %s: %s", field, data)
		}
	}

	// Saving again replaces the previous session.
	if err := SaveSession(path, &Session{MediaUserToken: "next", Storefront: "gb"}); err != nil {
		t.Fatalf("SaveSession (replace): %v", err)
	}
	if tok, _ := LoadSession(path); tok != "next" {
		t.Errorf("LoadSession after replace = %q, want next", tok)
	}
}

func TestSaveAndLoadSessionErrors(t *testing.T) {
	dir := t.TempDir()
	if err := SaveSession(filepath.Join(dir, "s.json"), nil); err == nil {
		t.Error("SaveSession(nil) should fail")
	}
	if err := SaveSession(filepath.Join(dir, "s.json"), &Session{}); err == nil {
		t.Error("SaveSession without a token should fail")
	}
	// A file where the directory should be makes the save fail.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveSession(filepath.Join(blocker, "s.json"), &Session{MediaUserToken: "x"}); err == nil {
		t.Error("SaveSession under a regular file should fail")
	}

	// A token is trimmed when read back, so a file edited by hand still works.
	padded := filepath.Join(dir, "padded.json")
	if err := os.WriteFile(padded, []byte(`{"media_user_token":"  spaced-token  "}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, ok := LoadSession(padded); !ok || tok != "spaced-token" {
		t.Errorf("LoadSession(padded) = %q, %v; want spaced-token", tok, ok)
	}

	for name, body := range map[string]string{
		"invalid JSON": "{",
		"empty token":  `{"media_user_token":"   "}`,
		"no token":     `{"storefront":"us"}`,
	} {
		bad := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(bad, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if tok, ok := LoadSession(bad); ok || tok != "" {
			t.Errorf("%s: LoadSession = %q, %v; want empty, false", name, tok, ok)
		}
	}
}
