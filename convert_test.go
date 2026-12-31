package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// writeToneM4A writes a short AAC ".m4a" file with a title tag using ffmpeg.
func writeToneM4A(t *testing.T, path string) {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=duration=0.5",
		"-metadata", "title=Fixture", "-c:a", "aac", path).CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestLocalConversion(t *testing.T) {
	ffmpeg := requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "test tone.M4A")
	writeToneM4A(t, src)
	before, err := os.ReadFile(src)
	require.NoError(t, err)

	// convertTo writes a 320 kbps MP3 with the source's tags and keeps the source.
	dest := filepath.Join(dir, "converted")
	dst, err := convertTo(t.Context(), ffmpeg, src, dest, false)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dest, "test tone.mp3"), dst)
	entries, err := os.ReadDir(dest)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	probe, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,bit_rate:format_tags=title", dst).Output()
	require.NoError(t, err)
	for _, field := range []string{"codec_name=mp3", "bit_rate=320000", "title=Fixture"} {
		require.Contains(t, string(probe), field)
	}
	after, err := os.ReadFile(src)
	require.NoError(t, err)
	require.Equal(t, before, after)

	// Without overwrite an existing MP3 is kept and reported.
	require.NoError(t, os.WriteFile(dst, []byte("keep"), 0o600))
	_, err = convertTo(t.Context(), ffmpeg, src, dest, false)
	require.ErrorContains(t, err, "already exists")
	saved, err := os.ReadFile(dst)
	require.NoError(t, err)
	require.Equal(t, "keep", string(saved))

	// With overwrite the existing MP3 is replaced.
	_, err = convertTo(t.Context(), ffmpeg, src, dest, true)
	require.NoError(t, err)
	saved, err = os.ReadFile(dst)
	require.NoError(t, err)
	require.NotEqual(t, "keep", string(saved))
	require.FileExists(t, dst)
	_, err = os.Stat(dst)
	require.NoError(t, err)

	// Inputs that are not .m4a files or do not exist fail.
	_, err = convertTo(t.Context(), ffmpeg, filepath.Join(dir, "song.mp3"), dest, false)
	require.ErrorContains(t, err, ".m4a")
	_, err = convertTo(t.Context(), ffmpeg, filepath.Join(dir, "missing.m4a"), dest, false)
	require.Error(t, err)

	// A broken download fails conversion and leaves no MP3 behind.
	bad := filepath.Join(dir, "broken.m4a")
	brokenOut := filepath.Join(dir, "broken-out")
	require.NoError(t, os.WriteFile(bad, []byte("broken"), 0o600))
	_, err = convertTo(t.Context(), ffmpeg, bad, brokenOut, false)
	require.Error(t, err)
	entries, err = os.ReadDir(brokenOut)
	require.NoError(t, err)
	require.Empty(t, entries)

	// A cancelled context stops the conversion.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = convertTo(ctx, ffmpeg, src, filepath.Join(dir, "cancelled"), false)
	require.Error(t, err)
}
