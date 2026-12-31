package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/636f6e6e6f72/appledl/internal/model"
)

// Resource is a parsed Apple Music share URL: storefront, kind ("song",
// "album" or "playlist"), catalog ID and canonical URL.
type Resource struct{ Store, Kind, ID, URL string }

var pathPattern = regexp.MustCompile(`^/([a-z]{2})/(album|playlist|song)/(?:[^/]+/)?([a-zA-Z0-9._-]+)/?$`)
var numeric = regexp.MustCompile(`^[1-9][0-9]*$`)
var playlistID = regexp.MustCompile(`^pl\.[a-zA-Z0-9_-]+$`)
var invalid = errors.New("invalid Apple Music share URL")

// Parse parses an Apple Music share URL such as
// https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509.
func Parse(raw string) (Resource, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Host != "music.apple.com" || u.User != nil {
		return Resource{}, invalid
	}
	m := pathPattern.FindStringSubmatch(u.Path)
	if m == nil {
		return Resource{}, invalid
	}
	r := Resource{Store: m[1], Kind: m[2], ID: m[3]}
	if r.Kind == "playlist" {
		if !playlistID.MatchString(r.ID) {
			return Resource{}, invalid
		}
	} else if !numeric.MatchString(r.ID) {
		return Resource{}, invalid
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return Resource{}, invalid
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.ForceQuery = false
	if q.Has("i") {
		if r.Kind != "album" || len(q["i"]) != 1 || !numeric.MatchString(q.Get("i")) {
			return Resource{}, invalid
		}
		r.Kind = "song"
		r.ID = q.Get("i")
		u.RawQuery = "i=" + r.ID
	}
	r.URL = u.String()
	return r, nil
}

type key struct{ store, kind, id string }

// Client is scoped to one sequential resolution pass.
type Client struct {
	http  http.Client
	cache map[key]model.Playlist
}

// New returns a Client that caches resolved pages. timeout applies to each
// HTTP attempt; transport may be nil for the default one.
func New(timeout time.Duration, transport http.RoundTripper) *Client {
	return &Client{http: http.Client{Timeout: timeout, Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		_, err := Parse(req.URL.String())
		return err
	}}, cache: make(map[key]model.Playlist)}
}

// Resolve fetches the page for r and expands it into its songs in order.
// Results are cached by storefront, kind and ID.
func (c *Client) Resolve(ctx context.Context, r Resource) (model.Playlist, error) {
	k := key{r.Store, r.Kind, r.ID}
	if p, ok := c.cache[k]; ok {
		return p, nil
	}
	verified, err := Parse(r.URL)
	if err != nil || verified != r {
		return model.Playlist{}, invalid
	}
	p, err := c.resolvePages(ctx, r)
	if err != nil {
		return model.Playlist{}, err
	}
	c.cache[k] = p
	if r.Kind == "album" {
		for _, s := range p.Songs {
			songKey := key{r.Store, "song", s.ID}
			if _, ok := c.cache[songKey]; ok {
				continue
			}
			c.cache[songKey] = model.Playlist{ID: s.ID, Name: s.Title, URL: s.URL, Songs: []model.Song{s}}
		}
	}
	return p, nil
}

func (c *Client) fetch(ctx context.Context, raw string) ([]byte, error) {
	const limit = 32 << 20
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, invalid
		}
		req.Header.Set("Accept-Language", "en-US")
		resp, err := c.http.Do(req)
		delay := 250 * time.Millisecond << attempt
		if err == nil {
			if resp.StatusCode == 200 {
				var b []byte
				b, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
				resp.Body.Close()
				if len(b) > limit {
					return nil, errors.New("metadata exceeds 32 MiB")
				}
				if err == nil {
					return b, nil
				}
			} else {
				resp.Body.Close()
				code := resp.StatusCode
				err = fmt.Errorf("Apple Music HTTP %d", code)
				if code != 408 && code != 429 && code < 500 {
					return nil, err
				}
				v := resp.Header.Get("Retry-After")
				if n, e := strconv.ParseUint(v, 10, 32); e == nil {
					delay = max(delay, time.Duration(n)*time.Second)
				} else if t, e := http.ParseTime(v); e == nil {
					delay = max(delay, time.Until(t))
				}
			}
		} else {
			err = errors.New("Apple Music request failed or timed out")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt >= 3 || delay > 30*time.Second {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}
