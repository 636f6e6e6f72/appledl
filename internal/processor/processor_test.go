package processor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/636f6e6e6f72/appledl/internal/downloader"
	"github.com/636f6e6e6f72/appledl/internal/model"
)

func TestMock(t *testing.T) {
	errTest := errors.New("test")
	mock := downloader.NewMock(zap.NewNop(), time.Millisecond, func(s model.Song) error {
		if s.ID == "2" {
			return errTest
		}
		return nil
	})
	songs := []model.Song{{ID: "1"}, {ID: "2"}, {ID: "1"}, {ID: "3"}}
	require.Equal(t, []model.Song{songs[0], songs[1], songs[3]}, Unique(songs))
	require.Equal(t, []error{nil, errTest, nil, nil}, New(mock, 3).Run(t.Context(), songs))
	require.ElementsMatch(t, songs, mock.Calls())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, mock.Download(ctx, songs[0]), context.Canceled)
	require.Len(t, mock.Calls(), 5)
}

type blockingSink struct{ started chan string }

func (s blockingSink) Download(ctx context.Context, v model.Song) error {
	s.started <- v.ID
	<-ctx.Done()
	return ctx.Err()
}

func TestReplacementAndBound(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	sink := blockingSink{make(chan string, 4)}
	done := make(chan []error, 1)
	go func() { done <- New(sink, 2).Run(ctx, []model.Song{{ID: "1"}, {ID: "2"}, {ID: "3"}, {ID: "4"}}) }()
	for range 2 {
		select {
		case <-sink.started:
		case <-ctx.Done():
			t.Fatal("workers did not start")
		}
	}
	cancel()
	for _, err := range <-done {
		require.ErrorIs(t, err, context.Canceled)
	}
	require.Empty(t, sink.started)
}
