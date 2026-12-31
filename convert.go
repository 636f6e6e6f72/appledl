package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// convertTo converts the local .m4a file src to a 320 kbps MP3 in dir and
// returns the MP3 path. Without overwrite an existing MP3 is kept and
// reported as an error; with overwrite it is replaced atomically. It runs
// ffmpeg, so it needs ffmpeg with libmp3lame on PATH.
func convertTo(ctx context.Context, ffmpeg, src, dir string, overwrite bool) (string, error) {
	ext := filepath.Ext(src)
	if !strings.EqualFold(ext, ".m4a") {
		return "", errors.New("expected a local .m4a file")
	}
	path, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular file")
	}
	if dir == "" {
		dir = filepath.Dir(src)
	}
	dst := filepath.Join(dir, strings.TrimSuffix(filepath.Base(src), ext)+".mp3")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if _, err := os.Lstat(dst); err == nil {
		if !overwrite {
			return "", fmt.Errorf("%s already exists", dst)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}

	tmp, err := os.CreateTemp(dir, ".appledl-*.mp3")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Close(); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-v", "error", "-xerror", "-y",
		"-protocol_whitelist", "file", "-f", "mov", "-i", path, "-map", "0:a:0", "-map_metadata", "0",
		"-c:a", "libmp3lame", "-b:a", "320k", "-abort_on", "empty_output", "-f", "mp3", "file:"+tmp.Name())
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("ffmpeg: %w %s", err, strings.TrimSpace(string(output)))
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Publish only complete audio: replace atomically when overwriting, and
	// never replace a concurrently created file otherwise.
	if overwrite {
		if err := os.Rename(tmp.Name(), dst); err != nil {
			return "", err
		}
	} else if err := os.Link(tmp.Name(), dst); err != nil {
		return "", err
	}
	return dst, nil
}
