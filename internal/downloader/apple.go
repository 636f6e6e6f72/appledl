package downloader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"

	"go.uber.org/zap"

	"github.com/636f6e6e6f72/appledl/downloadlib"
	"github.com/636f6e6e6f72/appledl/internal/model"
)

// ErrUnauthenticated reports that no Apple Music session was available or
// Apple rejected the stored one. The fix is to run `appledl login`.
var ErrUnauthenticated = errors.New("unauthenticated")

// Environment variables read by the real downloader.
const (
	envWidevineDevice = "WIDEVINE_DEVICE"
	envMediaUserToken = "APPLE_MEDIA_USER_TOKEN"
)

// Compile-time check that AppleDownloader satisfies Downloader.
var _ Downloader = (*AppleDownloader)(nil)

// AppleDownloader downloads full-length tracks with downloadlib.
// It is safe for concurrent use: one Session is shared by all workers.
type AppleDownloader struct {
	sess  *downloadlib.Session
	dir   string
	log   *zap.Logger
	bytes atomic.Int64
}

// OpenApple prepares the real downloader. It loads the Widevine device
// (WIDEVINE_DEVICE when set, otherwise the built-in default device), checks
// that mp4decrypt is installed, creates dir, and finds a signed-in Apple
// Music session: the APPLE_MEDIA_USER_TOKEN environment variable first, then
// the session saved at sessionPath by `appledl login`. When neither yields a
// session Apple accepts, the returned error wraps ErrUnauthenticated.
func OpenApple(ctx context.Context, log *zap.Logger, dir, sessionPath string) (*AppleDownloader, error) {
	if log == nil {
		log = zap.NewNop()
	}
	dev, err := widevineDevice()
	if err != nil {
		return nil, err
	}
	log.Debug("loaded Widevine device", zap.String("source", deviceSource()), zap.Int("client_id_bytes", len(dev.ClientID)))
	if _, err := exec.LookPath("mp4decrypt"); err != nil {
		return nil, errors.New("mp4decrypt not found in PATH: install Bento4, for example with `brew install bento4`")
	}
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}

	sess, err := appleSession(ctx, sessionPath, log)
	if err != nil {
		return nil, err
	}
	sess.Device = dev
	sess.Logger = log
	return &AppleDownloader{sess: sess, dir: dir, log: log}, nil
}

// Download fetches the song at s.URL into the output directory and records
// its size. Cancellation through ctx aborts the track.
func (a *AppleDownloader) Download(ctx context.Context, s model.Song) error {
	_, err := a.DownloadFile(ctx, s)
	return err
}

// DownloadFile is Download that also returns the path of the written .m4a
// file, for callers that post-process the audio (such as MP3 conversion).
func (a *AppleDownloader) DownloadFile(ctx context.Context, s model.Song) (string, error) {
	path, err := a.sess.DownloadTo(ctx, s.URL, a.dir)
	if err != nil {
		return "", fmt.Errorf("%s - %s: %w", s.Artist, s.Title, err)
	}
	if fi, err := os.Stat(path); err == nil {
		a.bytes.Add(fi.Size())
	}
	a.log.Debug("downloaded track",
		zap.String("song_id", s.ID),
		zap.String("artist", s.Artist),
		zap.String("title", s.Title),
		zap.String("path", path),
	)
	return path, nil
}

// Bytes reports the total size of the files downloaded so far.
func (a *AppleDownloader) Bytes() int64 { return a.bytes.Load() }

// deviceSource names where the Widevine device came from, for logs.
func deviceSource() string {
	if path := strings.TrimSpace(os.Getenv(envWidevineDevice)); path != "" {
		return path
	}
	return "built-in default"
}

// widevineDevice loads the device named by WIDEVINE_DEVICE, or the built-in
// public L3 device when the variable is unset.
func widevineDevice() (*downloadlib.Device, error) {
	path := strings.TrimSpace(os.Getenv(envWidevineDevice))
	if path == "" {
		dev, err := downloadlib.DefaultDevice()
		if err != nil {
			return nil, fmt.Errorf("load built-in Widevine device: %w", err)
		}
		return dev, nil
	}
	dev, err := downloadlib.LoadDevice(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envWidevineDevice, err)
	}
	return dev, nil
}

// appleToken is a stored media-user-token and where it came from.
type appleToken struct {
	source string
	token  string
}

// appleTokens lists stored media-user-tokens in the order they are tried: the
// environment variable first, then the saved session file.
func appleTokens(sessionPath string) []appleToken {
	var tokens []appleToken
	if tok := strings.TrimSpace(os.Getenv(envMediaUserToken)); tok != "" {
		tokens = append(tokens, appleToken{source: envMediaUserToken, token: tok})
	}
	if tok, ok := downloadlib.LoadSession(sessionPath); ok {
		tokens = append(tokens, appleToken{source: sessionPath, token: tok})
	}
	return tokens
}

// appleSession returns a session whose token Apple accepts. It never opens a
// browser: without a usable token it returns ErrUnauthenticated so the caller
// can tell the user to run `appledl login`.
func appleSession(ctx context.Context, sessionPath string, log *zap.Logger) (*downloadlib.Session, error) {
	tokens := appleTokens(sessionPath)
	if len(tokens) == 0 {
		return nil, fmt.Errorf("%w: no saved Apple Music session, run `appledl login` to sign in", ErrUnauthenticated)
	}
	var rejected error
	for _, tok := range tokens {
		sess, err := downloadlib.NewSession(ctx, tok.token)
		if err != nil {
			return nil, fmt.Errorf("create Apple Music session: %w", err)
		}
		acct, err := sess.Account(ctx)
		if err != nil {
			log.Warn("Apple Music session rejected", zap.String("source", tok.source), zap.Error(err))
			rejected = err
			continue
		}
		log.Debug("signed in to Apple Music",
			zap.String("source", tok.source),
			zap.String("storefront", sess.Storefront),
			zap.Bool("subscription_active", acct.Active),
		)
		if !acct.Active {
			log.Warn("Apple reports no active Apple Music subscription; full tracks may fail",
				zap.String("storefront", sess.Storefront))
		}
		return sess, nil
	}
	return nil, fmt.Errorf("%w: Apple rejected the Apple Music session (%v), run `appledl login` to sign in again", ErrUnauthenticated, rejected)
}
