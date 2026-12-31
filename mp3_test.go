package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/636f6e6e6f72/appledl/internal/model"
)

func TestOutputFormatValidation(t *testing.T) {
	const a = `{"title":"A","artist":"B","url":"https://music.apple.com/us/song/2"}`
	var out, diag bytes.Buffer
	require.Equal(t, 2, run(t.Context(), []string{"--output-format=flac"}, strings.NewReader(a), &out, &diag))
	require.Contains(t, diag.String(), "--output-format")
	// The mock produces no files, so mp3 output is a harmless no-op there.
	out.Reset()
	diag.Reset()
	require.Equal(t, 0, run(t.Context(), []string{"--offline", "--output-format=mp3"}, strings.NewReader(a), &out, &diag))
	require.Contains(t, out.String(), "Mocked successfully: 1")

	// Real downloads in mp3 mode need ffmpeg before anything else happens.
	t.Setenv("PATH", t.TempDir())
	out.Reset()
	diag.Reset()
	require.Equal(t, 1, run(t.Context(), []string{"--downloader=apple", "--output-format=mp3", "https://music.apple.com/us/song/2"}, strings.NewReader(""), &out, &diag))
	require.Contains(t, diag.String(), "ffmpeg")
}

func requireFFmpeg(t *testing.T) string {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " unavailable")
		}
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	require.NoError(t, err)
	return ffmpeg
}

// fakeFileDownloader stands in for AppleDownloader: it writes a short .m4a
// into dir instead of downloading, or fails when err is set.
type fakeFileDownloader struct {
	dir     string
	name    string
	broken  bool
	err     error
	written []string
}

func (f *fakeFileDownloader) DownloadFile(ctx context.Context, s model.Song) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if f.broken {
		p := filepath.Join(f.dir, "broken.m4a")
		return p, os.WriteFile(p, []byte("broken"), 0o600)
	}
	p := filepath.Join(f.dir, f.name)
	out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=duration=0.5",
		"-metadata", "title=Fixture", "-c:a", "aac", p).CombinedOutput()
	if err != nil {
		return "", errors.New(string(out))
	}
	f.written = append(f.written, p)
	return p, nil
}

func TestMP3Downloader(t *testing.T) {
	ffmpeg := requireFFmpeg(t)
	scratch := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "music")
	fake := &fakeFileDownloader{dir: scratch, name: "test tone.m4a"}
	m := &mp3Downloader{inner: fake, ffmpeg: ffmpeg, dir: outDir}
	song := model.Song{ID: "1", Title: "Fixture", Artist: "Tester"}

	require.NoError(t, m.Download(t.Context(), song))
	dst := filepath.Join(outDir, "test tone.mp3")
	entries, err := os.ReadDir(outDir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "test tone.mp3", entries[0].Name())
	probe, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,bit_rate:format_tags=title", dst).Output()
	require.NoError(t, err)
	for _, field := range []string{"codec_name=mp3", "bit_rate=320000", "title=Fixture"} {
		require.Contains(t, string(probe), field)
	}
	fi, err := os.Stat(dst)
	require.NoError(t, err)
	require.Equal(t, fi.Size(), m.Bytes())
	// The intermediate .m4a is removed after conversion.
	_, err = os.Stat(fake.written[0])
	require.True(t, os.IsNotExist(err))

	// A second download of the same track replaces the MP3 instead of failing.
	require.NoError(t, m.Download(t.Context(), song))
	entries, err = os.ReadDir(outDir)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	// An inner download error is returned as is.
	innerErr := errors.New("network down")
	failing := &mp3Downloader{inner: &fakeFileDownloader{dir: scratch, err: innerErr}, ffmpeg: ffmpeg, dir: outDir}
	require.ErrorIs(t, failing.Download(t.Context(), song), innerErr)

	// A broken download fails the conversion and leaves no MP3 behind.
	brokenOut := filepath.Join(t.TempDir(), "out")
	broken := &mp3Downloader{inner: &fakeFileDownloader{dir: scratch, broken: true}, ffmpeg: ffmpeg, dir: brokenOut}
	err = broken.Download(t.Context(), song)
	require.ErrorContains(t, err, "converting to MP3")
	entries, err = os.ReadDir(brokenOut)
	require.NoError(t, err)
	require.Empty(t, entries)
}
