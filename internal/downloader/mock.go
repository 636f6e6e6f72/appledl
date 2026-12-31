package downloader

import (
	"context"
	"slices"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/636f6e6e6f72/appledl/internal/model"
)

// Downloader fetches the audio for one song. Implementations must be safe
// for concurrent use, honor ctx, and return an error for a single song
// without stopping other workers.
type Downloader interface {
	Download(context.Context, model.Song) error
}

// Compile-time check that MockDownloader satisfies Downloader.
var _ Downloader = (*MockDownloader)(nil)

// MockDownloader simulates downloads: it records each call and optionally
// sleeps, without touching the network or disk.
type MockDownloader struct {
	mu      sync.Mutex
	calls   []model.Song
	latency time.Duration
	fail    func(model.Song) error
	log     *zap.Logger
}

// NewMock returns a MockDownloader that sleeps for latency per call and, when
// fail is non-nil, fails the songs it reports an error for. fail must be safe
// to call concurrently.
func NewMock(log *zap.Logger, latency time.Duration, fail func(model.Song) error) *MockDownloader {
	return &MockDownloader{log: log, latency: latency, fail: fail}
}

// Calls returns a snapshot of the songs passed to Download so far.
func (m *MockDownloader) Calls() []model.Song {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// Download records the call, waits for the configured latency and then
// reports fail(s), if any. It returns ctx.Err() when ctx is done.
func (m *MockDownloader) Download(ctx context.Context, s model.Song) error {
	m.mu.Lock()
	m.calls = append(m.calls, s)
	m.mu.Unlock()
	m.log.Debug("mock download", zap.String("artist", s.Artist), zap.String("title", s.Title), zap.String("url", s.URL))
	if m.latency > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.latency):
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.fail != nil {
		return m.fail(s)
	}
	return nil
}
