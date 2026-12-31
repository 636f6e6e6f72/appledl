package downloader

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/636f6e6e6f72/appledl/downloadlib"
)

func TestAppleTokens(t *testing.T) {
	dir := t.TempDir()
	sessionPath := filepath.Join(dir, "session.json")

	// Nothing stored: no candidates.
	t.Setenv(envMediaUserToken, "")
	require.Empty(t, appleTokens(sessionPath))

	// A saved session alone.
	require.NoError(t, downloadlib.SaveSession(sessionPath, &downloadlib.Session{MediaUserToken: "saved-token"}))
	tokens := appleTokens(sessionPath)
	require.Len(t, tokens, 1)
	require.Equal(t, "saved-token", tokens[0].token)
	require.Equal(t, sessionPath, tokens[0].source)

	// The environment variable is tried before the saved session.
	t.Setenv(envMediaUserToken, "env-token")
	tokens = appleTokens(sessionPath)
	require.Len(t, tokens, 2)
	require.Equal(t, appleToken{source: envMediaUserToken, token: "env-token"}, tokens[0])
	require.Equal(t, appleToken{source: sessionPath, token: "saved-token"}, tokens[1])

	// An unreadable session file is ignored.
	require.NoError(t, os.WriteFile(sessionPath, []byte("not json"), 0o600))
	tokens = appleTokens(sessionPath)
	require.Len(t, tokens, 1)
	require.Equal(t, "env-token", tokens[0].token)
}

func TestAppleSessionUnauthenticated(t *testing.T) {
	t.Setenv(envMediaUserToken, "")
	err := func() error {
		_, err := appleSession(context.Background(), filepath.Join(t.TempDir(), "missing.json"), zap.NewNop())
		return err
	}()
	require.ErrorIs(t, err, ErrUnauthenticated)
	require.ErrorContains(t, err, "appledl login")
}

func TestWidevineDevice(t *testing.T) {
	// Without WIDEVINE_DEVICE the built-in public device is used.
	t.Setenv(envWidevineDevice, "")
	dev, err := widevineDevice()
	require.NoError(t, err)
	require.NotNil(t, dev.PrivateKey)
	require.NotEmpty(t, dev.ClientID)
	require.Equal(t, "built-in default", deviceSource())

	// A path in WIDEVINE_DEVICE overrides it.
	path := filepath.Join(t.TempDir(), "own.wvd")
	raw, err := os.ReadFile("../../downloadlib/testdata/default.wvd")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	t.Setenv(envWidevineDevice, path)
	dev, err = widevineDevice()
	require.NoError(t, err)
	require.NotNil(t, dev.PrivateKey)
	require.Equal(t, path, deviceSource())

	// A missing or broken file is reported with its variable name.
	t.Setenv(envWidevineDevice, filepath.Join(t.TempDir(), "missing.wvd"))
	_, err = widevineDevice()
	require.ErrorContains(t, err, envWidevineDevice)

	// With a device available, OpenApple gets as far as checking the session.
	if _, err := exec.LookPath("mp4decrypt"); err == nil {
		t.Setenv(envWidevineDevice, "")
		t.Setenv(envMediaUserToken, "")
		_, err = OpenApple(t.Context(), nil, t.TempDir(), filepath.Join(t.TempDir(), "missing-session.json"))
		require.ErrorIs(t, err, ErrUnauthenticated)
	}
}
