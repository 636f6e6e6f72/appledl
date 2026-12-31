package downloader

import (
	"context"
	"os"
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

func TestOpenAppleNeedsEnvironment(t *testing.T) {
	t.Setenv(envWidevineDevice, "")
	_, err := OpenApple(t.Context(), nil, t.TempDir(), "")
	require.ErrorContains(t, err, envWidevineDevice)

	t.Setenv(envWidevineDevice, filepath.Join(t.TempDir(), "missing.wvd"))
	_, err = OpenApple(t.Context(), nil, t.TempDir(), "")
	require.ErrorContains(t, err, "widevine device")
}
