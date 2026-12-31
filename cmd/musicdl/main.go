// Command musicdl downloads full-length Apple Music tracks from
// music.apple.com song or album URLs.
//
// It is the library-first sibling of appledl: same downloadlib package, same
// session file, but flag-driven (URLs as arguments or from files) with an
// optional Apple ID password sign-in for terminals without a browser.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/636f6e6e6f72/appledl/downloadlib"
)

const usageText = `musicdl downloads full-length Apple Music tracks from music.apple.com song or album URLs.

Usage:
  musicdl login [--no-browser] [--session PATH]
  musicdl [flags] <url> [<url>...]
  musicdl [flags] -f urls.txt
  cat urls.txt | musicdl [flags] -f -

"musicdl login" signs in once and saves the session (shared with appledl), so
downloads need no Apple ID. Downloads also sign in automatically when no valid
session exists.

A song URL is a /song/... URL or an album URL carrying ?i=<song id>. An album
URL without ?i= expands to all of its tracks. Each track is downloaded in turn
with a short pause between calls; a track that fails or has no stream is
reported and skipped.

Flags:
  -f, --file PATH     read URLs from PATH, one per line ("-" reads stdin); repeatable
  -o, --out DIR       directory to write .m4a files into (default ".")
      --delay DUR     pause between tracks (default 1s)
      --no-browser    sign in with APPLE_ID / APPLE_PASSWORD instead of opening the browser
      --login         ignore any environment or saved token and sign in again
      --session PATH  where the media-user-token is cached
                      (default "~/Library/Application Support/appledl/session.json")
  -h, --help          show this help

Environment:
  APPLE_MEDIA_USER_TOKEN    media-user-token cookie from a signed-in music.apple.com (skips sign-in)
  APPLE_ID, APPLE_PASSWORD  Apple ID credentials used by --no-browser sign-in
  WIDEVINE_DEVICE           optional: path to a .wvd Widevine L3 device file to use instead
                            of the built-in public device

On first run with no token, the default browser opens Apple's sign-in page.
The resulting token is cached in the session file for next time.

The exit status is 1 if any URL or track failed or was skipped.
`

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

var stdin = bufio.NewReader(os.Stdin)

// readLine prompts on stderr and reads one line from stdin.
func readLine(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	line, err := stdin.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// newLogger builds the zap logger for messages on stderr.
func newLogger(w io.Writer) *zap.Logger {
	cfg := zap.NewDevelopmentEncoderConfig()
	cfg.EncodeTime = zapcore.TimeEncoderOfLayout("15:04:05.000")
	core := zapcore.NewCore(zapcore.NewConsoleEncoder(cfg), zapcore.Lock(zapcore.AddSync(w)), zapcore.InfoLevel)
	return zap.New(core)
}

func main() {
	logger := newLogger(os.Stderr)
	defer func() { _ = logger.Sync() }()
	if err := run(logger, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		logger.Error("musicdl failed", zap.Error(err))
		os.Exit(1)
	}
}

func run(logger *zap.Logger, args []string) error {
	if len(args) > 0 && args[0] == "login" {
		return runLogin(logger, args[1:])
	}
	fs := flag.NewFlagSet("musicdl", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usageText) }
	var files stringList
	outDir := "."
	delay := time.Second
	noBrowser := false
	forceLogin := false
	sessionPath := downloadlib.DefaultSessionPath()
	fs.Var(&files, "f", "read URLs from a file (repeatable)")
	fs.Var(&files, "file", "read URLs from a file (repeatable)")
	fs.StringVar(&outDir, "o", outDir, "output directory")
	fs.StringVar(&outDir, "out", outDir, "output directory")
	fs.DurationVar(&delay, "delay", delay, "pause between tracks")
	fs.BoolVar(&noBrowser, "no-browser", noBrowser, "sign in with Apple ID and password instead of the browser")
	fs.BoolVar(&forceLogin, "login", forceLogin, "ignore environment and saved tokens and sign in again")
	fs.StringVar(&sessionPath, "session", sessionPath, "session cache file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	urls := append([]string(nil), fs.Args()...)
	for _, f := range files {
		lines, err := readURLFile(f)
		if err != nil {
			return err
		}
		urls = append(urls, lines...)
	}
	if len(urls) == 0 {
		fs.Usage()
		return errors.New("no URLs given")
	}
	if delay < 0 {
		return errors.New("--delay must not be negative")
	}

	dev, err := widevineDevice()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sess, err := acquireSession(ctx, logger, sessionPath, forceLogin, noBrowser)
	if err != nil {
		return err
	}
	sess.Device = dev
	sess.Logger = logger

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	// Resolve every URL to tracks first, then download them in one loop.
	var queue []*downloadlib.Song
	failedURLs := 0
	for _, raw := range urls {
		pu, err := downloadlib.ParsePageURL(raw)
		if err != nil {
			logger.Error("skipping URL", zap.String("url", raw), zap.Error(err))
			failedURLs++
			continue
		}
		var songs []downloadlib.Song
		if pu.Kind == "album" {
			songs, err = sess.LookupAlbum(ctx, raw)
			if err == nil {
				logger.Info("album resolved", zap.String("url", raw), zap.Int("tracks", len(songs)))
			}
		} else {
			var song *downloadlib.Song
			song, err = sess.Lookup(ctx, raw)
			if errors.Is(err, downloadlib.ErrNoHLS) && song != nil {
				songs, err = []downloadlib.Song{*song}, nil
			} else if err == nil {
				songs = []downloadlib.Song{*song}
			}
		}
		if err != nil {
			logger.Error("cannot resolve URL", zap.String("url", raw), zap.Error(err))
			failedURLs++
			continue
		}
		for i := range songs {
			queue = append(queue, &songs[i])
		}
	}

	downloaded, skipped, failed := 0, 0, 0
	for i, song := range queue {
		if ctx.Err() != nil {
			break
		}
		if song.HLS == "" {
			logger.Warn("skipping track with no HLS stream URL", zap.String("song", songLabel(song)), zap.String("id", song.ID))
			skipped++
		} else {
			start := time.Now()
			path, err := sess.DownloadSong(ctx, song, outDir)
			if err != nil {
				logger.Error("download failed", zap.String("song", songLabel(song)), zap.String("id", song.ID), zap.Error(err))
				failed++
			} else {
				downloaded++
				logger.Info("downloaded", zap.String("path", path), zap.Duration("took", time.Since(start).Round(100*time.Millisecond)))
			}
		}
		if i < len(queue)-1 {
			if err := sleepCtx(ctx, delay); err != nil {
				break
			}
		}
	}

	total := len(queue) + failedURLs
	logger.Info("done",
		zap.Int("downloaded", downloaded),
		zap.Int("total", total),
		zap.Int("skipped", skipped),
		zap.Int("failed", failed),
		zap.Int("unresolved_urls", failedURLs),
	)
	if downloaded < total {
		os.Exit(1)
	}
	return nil
}

// widevineDevice loads the device named by WIDEVINE_DEVICE, or the built-in
// public L3 device when the variable is unset.
func widevineDevice() (*downloadlib.Device, error) {
	path := strings.TrimSpace(os.Getenv("WIDEVINE_DEVICE"))
	if path == "" {
		return downloadlib.DefaultDevice()
	}
	return downloadlib.LoadDevice(path)
}

func songLabel(s *downloadlib.Song) string {
	switch {
	case s.Artist != "" && s.Name != "":
		return s.Artist + " - " + s.Name
	case s.Name != "":
		return s.Name
	default:
		return s.ID
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// readURLFile reads URLs one per line, ignoring blank lines and # comments.
func readURLFile(path string) ([]string, error) {
	var r io.Reader
	if path == "-" {
		r = os.Stdin
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("open URL file: %w", err)
		}
		defer f.Close()
		r = f
	}
	var urls []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		urls = append(urls, line)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read URL file %s: %w", path, err)
	}
	return urls, nil
}

// acquireSession finds a working session: the APPLE_MEDIA_USER_TOKEN
// environment variable, then the saved session file, each checked against
// Apple's account endpoint. If neither is valid it signs in, opening the
// default browser unless --no-browser was given.
func acquireSession(ctx context.Context, logger *zap.Logger, sessionPath string, forceLogin, noBrowser bool) (*downloadlib.Session, error) {
	type candidate struct{ source, token string }
	var candidates []candidate
	if !forceLogin {
		if tok := strings.TrimSpace(os.Getenv("APPLE_MEDIA_USER_TOKEN")); tok != "" {
			candidates = append(candidates, candidate{"APPLE_MEDIA_USER_TOKEN", tok})
		}
		if tok, ok := downloadlib.LoadSession(sessionPath); ok {
			candidates = append(candidates, candidate{"saved session", tok})
		}
	}
	for _, c := range candidates {
		sess, err := downloadlib.NewSession(ctx, c.token)
		if err != nil {
			logger.Warn("cannot create session", zap.String("source", c.source), zap.Error(err))
			continue
		}
		acct, err := sess.Account(ctx)
		if err != nil {
			logger.Warn("stored token was rejected, signing in again", zap.String("source", c.source), zap.Error(err))
			continue
		}
		logger.Info("signed in", zap.String("source", c.source), zap.String("storefront", strings.ToUpper(sess.Storefront)))
		if !acct.Active {
			logger.Warn("Apple reports no active Apple Music subscription; full tracks may fail")
		}
		return sess, nil
	}

	sess, err := interactiveLogin(ctx, logger, noBrowser)
	if err != nil {
		return nil, err
	}
	if err := downloadlib.SaveSession(sessionPath, sess); err != nil {
		logger.Warn("cannot save session", zap.String("path", sessionPath), zap.Error(err))
	}
	return sess, nil
}

// interactiveLogin signs in now: with the default browser unless noBrowser
// is set (or the browser flow fails and APPLE_ID / APPLE_PASSWORD are set),
// in which case it uses the Apple ID password flow.
func interactiveLogin(ctx context.Context, logger *zap.Logger, noBrowser bool) (*downloadlib.Session, error) {
	if noBrowser {
		return passwordLogin(ctx, logger)
	}
	sess, err := downloadlib.BrowserLogin(ctx)
	if err == nil {
		return sess, nil
	}
	logger.Warn("browser sign-in failed", zap.Error(err))
	if os.Getenv("APPLE_ID") != "" && os.Getenv("APPLE_PASSWORD") != "" {
		logger.Info("trying Apple ID sign-in from APPLE_ID / APPLE_PASSWORD")
		return passwordLogin(ctx, logger)
	}
	return nil, err
}

// runLogin implements "musicdl login": sign in and save the session so later
// downloads do not need to. It needs no Widevine device.
func runLogin(logger *zap.Logger, args []string) error {
	fs := flag.NewFlagSet("musicdl login", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage: musicdl login [--no-browser] [--session PATH]

Signs in to Apple Music and saves the session for later downloads (shared with
appledl). The default browser opens Apple's sign-in page; nothing is asked in
the terminal.

Flags:
      --no-browser    sign in with APPLE_ID / APPLE_PASSWORD in the terminal instead
      --session PATH  where the session is saved
                      (default "~/Library/Application Support/appledl/session.json")
  -h, --help          show this help
`)
	}
	noBrowser := false
	sessionPath := downloadlib.DefaultSessionPath()
	fs.BoolVar(&noBrowser, "no-browser", noBrowser, "sign in with Apple ID and password instead of the browser")
	fs.StringVar(&sessionPath, "session", sessionPath, "session cache file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("login: unexpected argument %q", fs.Arg(0))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sess, err := interactiveLogin(ctx, logger, noBrowser)
	if err != nil {
		return err
	}
	if err := downloadlib.SaveSession(sessionPath, sess); err != nil {
		return fmt.Errorf("save session: %w", err)
	}
	logger.Info("logged in", zap.String("storefront", strings.ToUpper(sess.Storefront)), zap.String("session", sessionPath))
	return nil
}

// passwordLogin signs in with an Apple ID, password and (when Apple asks) a
// two-factor code read from the terminal.
func passwordLogin(ctx context.Context, logger *zap.Logger) (*downloadlib.Session, error) {
	email := strings.TrimSpace(os.Getenv("APPLE_ID"))
	if email == "" {
		var err error
		if email, err = readLine("Apple ID: "); err != nil {
			return nil, fmt.Errorf("read Apple ID: %w", err)
		}
		email = strings.TrimSpace(email)
	}
	password := os.Getenv("APPLE_PASSWORD")
	if password == "" {
		var err error
		if password, err = readPassword("Apple ID password: "); err != nil {
			return nil, fmt.Errorf("read password: %w", err)
		}
	}
	codeFn := func() (string, error) {
		fmt.Fprintln(os.Stderr, "Apple sent a two-factor code to your trusted devices.")
		return readLine("Two-factor code: ")
	}
	sess, err := downloadlib.Login(ctx, email, password, codeFn)
	if err != nil {
		return nil, err
	}
	logger.Info("signed in with Apple ID", zap.String("storefront", strings.ToUpper(sess.Storefront)))
	return sess, nil
}
