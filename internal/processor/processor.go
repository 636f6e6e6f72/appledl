package processor

import (
	"context"
	"sync"

	"github.com/636f6e6e6f72/appledl/internal/downloader"
	"github.com/636f6e6e6f72/appledl/internal/model"
)

// Processor runs downloads on a bounded pool of workers.
type Processor struct {
	d       downloader.Downloader
	workers int
}

// New returns a Processor that runs downloads through d with at least one
// worker.
func New(d downloader.Downloader, workers int) *Processor { return &Processor{d, max(1, workers)} }

// Unique keeps the first occurrence of each song ID, preserving order.
func Unique(songs []model.Song) []model.Song {
	seen := make(map[string]bool)
	var out []model.Song
	for _, s := range songs {
		if !seen[s.ID] {
			out = append(out, s)
			seen[s.ID] = true
		}
	}
	return out
}

// Run assigns each result to its input position, independent of completion order.
func (p *Processor) Run(ctx context.Context, songs []model.Song) []error {
	results := make([]error, len(songs))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(p.workers, len(songs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					results[i] = ctx.Err()
					continue
				}
				results[i] = p.d.Download(ctx, songs[i])
			}
		}()
	}
	for i := range songs {
		select {
		case jobs <- i:
		case <-ctx.Done():
			results[i] = ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()
	return results
}
