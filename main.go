// Command appledl downloads Apple Music songs, albums and playlists as
// full-length audio files.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/636f6e6e6f72/appledl/downloadlib"
	"github.com/636f6e6e6f72/appledl/internal/apple"
	"github.com/636f6e6e6f72/appledl/internal/downloader"
	"github.com/636f6e6e6f72/appledl/internal/input"
	"github.com/636f6e6e6f72/appledl/internal/model"
	"github.com/636f6e6e6f72/appledl/internal/processor"
)

const usage = `appledl downloads Apple Music songs, albums and playlists as full-length audio.

Usage:
  appledl [flags] [song|album|playlist|file] URL|PATH|- ...
  appledl login [flags]

Run "appledl <url>" to download. If no Apple Music session is saved it prints
"unauthenticated" and asks you to run "appledl login", which opens your browser
once to sign in and saves the session for later downloads.

Environment:
  APPLE_MEDIA_USER_TOKEN  Apple Music token to use instead of the saved session
  WIDEVINE_DEVICE         own Widevine .wvd device file; a public test device is built in

Flags:`

func main() { os.Exit(start()) }

func start() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}

type options struct {
	format, action, successLabel string
	workers                      int
	unique, offline, verbose     bool
	latency, timeout             time.Duration
	backend, out, outputFormat   string
	sessionPath                  string
}

// byteCounter is implemented by downloaders that can report the total size of
// the files they wrote, for the summary's "Audio downloaded" line.
type byteCounter interface {
	Bytes() int64
}

// newLogger builds the zap logger used for diagnostics on w. Errors and
// warnings are always logged; debug details (download progress) only with
// verbose.
func newLogger(verbose bool, w io.Writer) *zap.Logger {
	level := zapcore.InfoLevel
	if verbose {
		level = zapcore.DebugLevel
	}
	cfg := zap.NewDevelopmentEncoderConfig()
	cfg.EncodeTime = zapcore.TimeEncoderOfLayout("15:04:05.000")
	core := zapcore.NewCore(zapcore.NewConsoleEncoder(cfg), zapcore.Lock(zapcore.AddSync(w)), level)
	return zap.New(core)
}

func run(ctx context.Context, args []string, stdin io.Reader, out, diag io.Writer) int {
	if len(args) > 0 && args[0] == "login" {
		return runLogin(ctx, args[1:], out, diag)
	}
	var o options
	f := pflag.NewFlagSet("appledl", pflag.ContinueOnError)
	f.SetOutput(diag)
	f.Usage = func() {
		fmt.Fprintln(diag, usage)
		f.PrintDefaults()
	}
	f.StringVar(&o.format, "format", "text", "text or jsonl")
	f.IntVar(&o.workers, "concurrency", 1, "parallel downloads (1-256)")
	f.BoolVar(&o.unique, "unique", false, "skip repeated song IDs")
	f.BoolVar(&o.offline, "offline", false, "use supplied song records without HTTP (defaults to the mock downloader)")
	f.BoolVar(&o.verbose, "verbose", false, "log debug details to stderr")
	f.DurationVar(&o.timeout, "timeout", 15*time.Second, "HTTP timeout per attempt")
	f.DurationVar(&o.latency, "latency", 0, "mock latency per song")
	f.StringVar(&o.backend, "downloader", "", "apple (default) or mock")
	f.StringVar(&o.out, "out", ".", "directory for downloaded audio files")
	f.StringVar(&o.outputFormat, "output-format", "m4a", "audio kept by downloads: m4a (as downloaded) or mp3 (converted, 320 kbps)")
	f.StringVar(&o.sessionPath, "session", downloadlib.DefaultSessionPath(), "file where 'appledl login' stores the Apple Music session")
	help := f.BoolP("help", "h", false, "show help")
	if f.Parse(args) != nil {
		return 2
	}
	if *help {
		f.Usage()
		return 0
	}
	if o.workers < 1 || o.workers > 256 || o.latency < 0 || o.timeout <= 0 || o.format != "text" && o.format != "jsonl" {
		fmt.Fprintln(diag, "invalid options, see --help")
		return 2
	}
	if o.outputFormat != "m4a" && o.outputFormat != "mp3" {
		fmt.Fprintln(diag, "invalid --output-format, want m4a or mp3")
		return 2
	}
	backend := o.backend
	if backend == "" {
		backend = "apple"
		if o.offline {
			backend = "mock"
		}
	}
	if backend != "apple" && backend != "mock" {
		fmt.Fprintln(diag, "invalid --downloader, want apple or mock")
		return 2
	}
	args = f.Args()
	kind := ""
	if len(args) > 0 {
		switch args[0] {
		case "playlist", "album", "song", "file":
			kind = args[0]
			args = args[1:]
		}
	}
	if len(args) == 0 {
		if file, ok := stdin.(*os.File); ok {
			if info, e := file.Stat(); e == nil && info.Mode()&os.ModeCharDevice != 0 {
				fmt.Fprintln(diag, "provide a URL, file or piped input")
				return 2
			}
		}
		args = []string{"-"}
	}

	logger := newLogger(o.verbose, diag)
	defer func() { _ = logger.Sync() }()

	var d downloader.Downloader
	if backend == "mock" {
		d = downloader.NewMock(logger, o.latency, nil)
		o.action = "MOCK DOWNLOAD"
		o.successLabel = "Mocked successfully"
	} else {
		appleDir := o.out
		ffmpeg := ""
		if o.outputFormat == "mp3" {
			var err error
			if ffmpeg, err = exec.LookPath("ffmpeg"); err != nil {
				fmt.Fprintln(diag, "output format mp3 requires ffmpeg with libmp3lame on PATH")
				return 1
			}
			scratch, err := os.MkdirTemp("", "appledl-")
			if err != nil {
				fmt.Fprintln(diag, "appledl:", err)
				return 1
			}
			defer os.RemoveAll(scratch)
			appleDir = scratch
		}
		apple, err := downloader.OpenApple(ctx, logger, appleDir, o.sessionPath)
		if err != nil {
			fmt.Fprintln(diag, "appledl:", err)
			return 1
		}
		d = apple
		if o.outputFormat == "mp3" {
			d = &mp3Downloader{inner: apple, ffmpeg: ffmpeg, dir: o.out, log: logger}
		}
		o.action = "DOWNLOAD"
		o.successLabel = "Downloaded successfully"
	}
	return o.process(ctx, logger, kind, args, stdin, out, diag, d)
}

func load(ctx context.Context, arg string, stdin io.Reader, fileOnly bool) ([]model.Song, error) {
	if arg == "-" {
		type result struct {
			songs []model.Song
			err   error
		}
		ready := make(chan result, 1)
		go func() { songs, err := input.Read("-", stdin); ready <- result{songs, err} }()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case v := <-ready:
			return v.songs, v.err
		}
	}
	if !fileOnly && strings.Contains(arg, "://") {
		return []model.Song{{URL: arg}}, nil
	}
	f, err := os.Open(arg)
	if err != nil {
		return nil, errors.New("cannot open input file")
	}
	defer f.Close()
	return input.Read(arg, f)
}

func (o options) process(ctx context.Context, logger *zap.Logger, kind string, args []string, stdin io.Reader, out, diag io.Writer, d downloader.Downloader) int {
	start := time.Now()
	client := apple.New(o.timeout, nil)
	var songs []model.Song
	playlists, failed, success := 0, 0, 0
	for n, arg := range args {
		if ctx.Err() != nil {
			return 130
		}
		records, err := load(ctx, arg, stdin, kind == "file")
		if err != nil {
			failed++
			logger.Error("cannot load input", zap.Int("input", n+1), zap.String("argument", arg), zap.Error(err))
			continue
		}
		for j, s := range records {
			if ctx.Err() != nil {
				return 130
			}
			r, err := apple.Parse(strings.TrimSpace(s.URL))
			if err == nil && kind != "" && kind != "file" && kind != r.Kind {
				err = fmt.Errorf("expected %s URL", kind)
			}
			if err == nil && o.offline {
				if r.Kind != "song" || s.ID != "" && s.ID != r.ID || strings.TrimSpace(s.Title) == "" || strings.TrimSpace(s.Artist) == "" {
					err = errors.New("offline requires title, artist and matching song URL")
				} else {
					s.ID = r.ID
					s.URL = r.URL
					songs = append(songs, s)
				}
			} else if err == nil {
				var p model.Playlist
				p, err = client.Resolve(ctx, r)
				if err == nil {
					songs = append(songs, p.Songs...)
					if r.Kind == "playlist" {
						playlists++
					}
				}
			}
			if err != nil {
				failed++
				logger.Error("cannot resolve input entry",
					zap.Int("input", n+1), zap.Int("entry", j+1), zap.String("url", s.URL), zap.Error(err))
			}
		}
	}
	discovered := len(songs)
	if o.unique {
		songs = processor.Unique(songs)
	}
	if ctx.Err() != nil {
		return 130
	}
	results := processor.New(d, o.workers).Run(ctx, songs)
	if ctx.Err() != nil {
		return 130
	}
	enc := json.NewEncoder(out)
	for i, s := range songs {
		status, errText := "Success", ""
		if results[i] != nil {
			status, errText = "Failed", results[i].Error()
			failed++
			logger.Error("download failed",
				zap.Int("position", i+1),
				zap.String("song_id", s.ID),
				zap.String("artist", s.Artist),
				zap.String("title", s.Title),
				zap.String("url", s.URL),
				zap.Error(results[i]),
			)
		} else {
			success++
		}
		var err error
		if o.format == "jsonl" {
			err = enc.Encode(struct {
				model.Song
				Status string `json:"status"`
				Error  string `json:"error,omitempty"`
			}{s, status, errText})
		} else {
			_, err = fmt.Fprintf(out, "[%d/%d] %s\nArtist: %s\nTitle: %s\nURL: %s\nStatus: %s\n", i+1, len(songs), o.action, s.Artist, s.Title, s.URL, status)
			if errText != "" {
				fmt.Fprintf(out, "Error: %s\n", errText)
			}
			if err == nil {
				_, err = fmt.Fprintln(out)
			}
		}
		if err != nil {
			logger.Error("cannot write output", zap.Error(err))
			return 1
		}
	}
	summary := out
	if o.format == "jsonl" {
		summary = diag
	}
	var audioBytes int64
	if b, ok := d.(byteCounter); ok {
		audioBytes = b.Bytes()
	}
	_, writeErr := fmt.Fprintf(summary, "========== Summary ==========\nPlaylists processed: %d\nSongs discovered:    %d\nDuplicates skipped:  %d\n%s: %d\nFailed:              %d\nAudio downloaded:    %d B\nRuntime:             %s\n=============================\n", playlists, discovered, discovered-len(songs), o.successLabel, success, failed, audioBytes, time.Since(start).Round(time.Millisecond))
	if ctx.Err() != nil {
		return 130
	}
	if failed > 0 || writeErr != nil {
		return 1
	}
	return 0
}
