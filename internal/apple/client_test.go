package apple

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const base = "https://music.apple.com/gb/"

func TestParse(t *testing.T) {
	for path, want := range map[string]string{"album/title/88?i=5&at=x": "song5", "album/88": "album88", "song/title/3": "song3", "playlist/test/pl.u-ab12": "playlistpl.u-ab12"} {
		r, e := Parse(base + path)
		require.NoError(t, e)
		require.Equal(t, "gb", r.Store)
		require.Equal(t, want, r.Kind+r.ID)
		require.NotContains(t, r.URL, "at=")
	}
	for _, u := range []string{"", base + "album/1?i=x", base + "album/1?i=2&i=3", base + "playlist/2", base + "song/abc", base + "artist/2", "https://music.apple.com.example/gb/song/1", "https://user@music.apple.com/gb/song/1", "http://music.apple.com/gb/song/1"} {
		_, err := Parse(u)
		require.Error(t, err, u)
	}
}

type route func(*http.Request) (*http.Response, error)

func (f route) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func serverClient(t *testing.T, h http.HandlerFunc) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	target, _ := url.Parse(s.URL)
	return New(time.Second, route(func(r *http.Request) (*http.Response, error) {
		req := r.Clone(r.Context())
		req.URL.Scheme = target.Scheme
		req.URL.Host = target.Host
		return s.Client().Transport.RoundTrip(req)
	}))
}

func fixture(kind, id string, count int, tracks, next string) string {
	return fmt.Sprintf(`<script id="serialized-server-data">{"data":[{"data":{"sections":[{"itemKind":"containerDetailHeaderLockup","items":[{"title":"Collection","trackCount":%d,"contentDescriptor":{"kind":"%s","identifiers":{"storeAdamID":"%s"}}}]},{"itemKind":"trackLockup","items":[%s],"next":"%s"}]}}]}</script>`, count, kind, id, tracks, next)
}

func track(id string) string {
	return fmt.Sprintf(`{"title":"Track","artistName":"Artist","duration":999,"trackNumber":3,"contentDescriptor":{"kind":"song","identifiers":{"storeAdamID":"%[1]s"},"url":"https://music.apple.com/gb/album/example/8?i=%[1]s"}}`, id)
}

func TestCatalog(t *testing.T) {
	var calls atomic.Int32
	c := serverClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if strings.Contains(r.URL.Path, "playlist") {
			song, next := "2", "?offset=1"
			if r.URL.Query().Has("offset") {
				song, next = "1", ""
			}
			fmt.Fprint(w, fixture("playlist", "pl.a", 2, track(song), next))
			return
		}
		fmt.Fprint(w, fixture("album", "8", 2, track("2")+","+track("1"), ""))
	})
	for _, path := range []string{"album/8?i=1", "album/8", "playlist/pl.a", "playlist/pl.a", "song/2"} {
		r, e := Parse(base + path)
		require.NoError(t, e)
		p, e := c.Resolve(t.Context(), r)
		require.NoError(t, e)
		if r.Kind == "song" {
			require.Len(t, p.Songs, 1)
			require.Equal(t, r.ID, p.Songs[0].ID)
			require.Equal(t, "Collection", p.Songs[0].Album)
		} else {
			require.Len(t, p.Songs, 2)
			require.Equal(t, "2", p.Songs[0].ID)
			require.Equal(t, "1", p.Songs[1].ID)
		}
		require.Equal(t, int64(999), p.Songs[0].DurationMS)
	}
	require.EqualValues(t, 4, calls.Load())
}

func TestInvalidPages(t *testing.T) {
	r, _ := Parse(base + "playlist/pl.a")
	for _, body := range []string{"no data", fixture("playlist", "pl.a", 2, track("1"), ""), fixture("playlist", "pl.a", 1, strings.Replace(track("1"), "Artist", "", 1), ""), fixture("playlist", "pl.a", 1, strings.Replace(track("1"), "?i=1", "?i=2", 1), ""), fixture("playlist", "pl.a", 1, track("1"), "https://example.com"), fixture("playlist", "pl.a", 1, track("1"), "?offset=1")} {
		c := serverClient(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
		_, e := c.Resolve(t.Context(), r)
		require.Error(t, e)
	}
}

func TestRetry(t *testing.T) {
	for _, code := range []int{429, 503, 404} {
		var n atomic.Int32
		c := serverClient(t, func(w http.ResponseWriter, _ *http.Request) {
			if n.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(code)
				return
			}
			fmt.Fprint(w, "ok")
		})
		_, err := c.fetch(t.Context(), base+"album/8")
		if code == 404 {
			require.ErrorContains(t, err, "404")
			require.EqualValues(t, 1, n.Load())
		} else {
			require.NoError(t, err)
			require.EqualValues(t, 2, n.Load())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := serverClient(t, func(w http.ResponseWriter, _ *http.Request) { cancel(); w.WriteHeader(503) })
	_, err := c.fetch(ctx, base+"album/8")
	require.ErrorIs(t, err, context.Canceled)
}
