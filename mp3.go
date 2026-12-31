package main

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"

	"go.uber.org/zap"

	"github.com/636f6e6e6f72/appledl/internal/downloader"
	"github.com/636f6e6e6f72/appledl/internal/model"
)

// Compile-time check that mp3Downloader satisfies Downloader.
var _ downloader.Downloader = (*mp3Downloader)(nil)

// fileDownloader is a Downloader that also reports the path of the file it
// wrote.
type fileDownloader interface {
	DownloadFile(context.Context, model.Song) (string, error)
}

// mp3Downloader wraps a downloader for --output-format mp3: each track is
// downloaded into a scratch directory as .m4a, converted to a 320 kbps MP3 in
// dir, and the intermediate .m4a is removed. It is safe for concurrent use.
type mp3Downloader struct {
	inner  fileDownloader
	ffmpeg string
	dir    string
	log    *zap.Logger
	bytes  atomic.Int64
}

// Bytes reports the total size of the MP3 files written so far.
func (m *mp3Downloader) Bytes() int64 { return m.bytes.Load() }

// Download fetches s through the wrapped downloader, converts the result to
// MP3 in m.dir and removes the intermediate .m4a.
func (m *mp3Downloader) Download(ctx context.Context, s model.Song) error {
	src, err := m.inner.DownloadFile(ctx, s)
	if err != nil {
		return err
	}
	dst, err := convertTo(ctx, m.ffmpeg, src, m.dir, true)
	if err != nil {
		return fmt.Errorf("%s - %s: converting to MP3: %w", s.Artist, s.Title, err)
	}
	_ = os.Remove(src)
	if fi, err := os.Stat(dst); err == nil {
		m.bytes.Add(fi.Size())
	}
	if m.log != nil {
		m.log.Debug("converted to MP3", zap.String("artist", s.Artist), zap.String("title", s.Title), zap.String("path", dst))
	}
	return nil
}
