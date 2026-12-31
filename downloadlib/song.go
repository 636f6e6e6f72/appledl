package downloadlib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Song is one downloadable Apple Music track.
type Song struct {
	ID     string
	Name   string
	Artist string
	Album  string
	HLS    string // master playlist URL (EnhancedHls, else DefaultHls)
}

// ErrNoHLS is returned (with the Song) when Apple catalog data has no HLS
// stream URL for the track.
var ErrNoHLS = errors.New("song has no HLS stream URL")

// PageURL is a parsed music.apple.com song or album page URL.
type PageURL struct {
	Storefront string
	Kind       string // "song" or "album"
	ID         string // song id when Kind=="song", album id when Kind=="album"
	AlbumID    string // album id from the URL path, if the URL carries one
}

// ParsePageURL parses a music.apple.com song or album page URL.
//
//   - An album URL carrying ?i=<song id> is a song (".../album/man-i-need/1817609404?i=1817609509").
//   - A /song/ URL carries the song id as its last numeric path segment.
//   - Any other /album/<slug>/<id> URL is an album.
func ParsePageURL(raw string) (*PageURL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	host := strings.ToLower(u.Hostname())
	if host != "music.apple.com" && !strings.HasSuffix(host, ".music.apple.com") {
		return nil, fmt.Errorf("not a music.apple.com URL: %q", raw)
	}
	var segs []string
	for _, s := range strings.Split(u.Path, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	if len(segs) == 0 {
		return nil, fmt.Errorf("no storefront or media in URL %q", raw)
	}
	pu := &PageURL{Storefront: "us"}
	if isStorefront(segs[0]) {
		pu.Storefront = strings.ToLower(segs[0])
		segs = segs[1:]
	}
	if len(segs) == 0 {
		return nil, fmt.Errorf("no media in URL %q", raw)
	}
	kind := segs[0]
	pathID := ""
	if kind == "song" || kind == "album" {
		for i := len(segs) - 1; i >= 1; i-- {
			if isDigits(segs[i]) {
				pathID = segs[i]
				break
			}
		}
		if kind == "album" && pathID != "" {
			pu.AlbumID = pathID
		}
	}
	// An album URL with ?i= points at one of its tracks.
	if q := u.Query().Get("i"); q != "" {
		if !isDigits(q) {
			return nil, fmt.Errorf("invalid song id ?i=%s in URL %q", q, raw)
		}
		pu.Kind = "song"
		pu.ID = q
		return pu, nil
	}
	switch {
	case kind == "song" && pathID != "":
		pu.Kind = "song"
		pu.ID = pathID
		return pu, nil
	case kind == "album" && pathID != "":
		pu.Kind = "album"
		pu.ID = pathID
		return pu, nil
	}
	return nil, fmt.Errorf("unsupported Apple Music URL (want a song or album): %q", raw)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isStorefront(s string) bool {
	if len(s) != 2 {
		return false
	}
	for i := 0; i < 2; i++ {
		c := s[i] | 0x20
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

func (s *Session) storefront(sf string) string {
	if sf != "" {
		return sf
	}
	if s.Storefront != "" {
		return s.Storefront
	}
	return "us"
}

// Lookup resolves a song page URL (a /song/ URL, or an album URL carrying
// ?i=<song id>) to a Song.
func (s *Session) Lookup(ctx context.Context, pageURL string) (*Song, error) {
	pu, err := ParsePageURL(pageURL)
	if err != nil {
		return nil, err
	}
	if pu.Kind != "song" {
		return nil, fmt.Errorf("%q is an album URL without a track id; use LookupAlbum", pageURL)
	}
	return s.lookupSong(ctx, pu.Storefront, pu.ID)
}

// lookupSong fetches one catalog song. Apple only includes extendedAssetUrls
// for `extend=extendedAssetUrls`, so if the spec's `extend[song]` form comes
// back without an HLS URL the alternate form is tried before giving up.
func (s *Session) lookupSong(ctx context.Context, storefront, songID string) (*Song, error) {
	sf := s.storefront(storefront)
	body, err := s.ampGet(ctx, fmt.Sprintf(ampSong, sf, songID))
	if err != nil {
		return nil, err
	}
	songs, err := parseSongsResponse(body)
	if err != nil {
		return nil, err
	}
	if len(songs) == 0 {
		return nil, fmt.Errorf("song %s not found in storefront %s", songID, sf)
	}
	song := songs[0]
	if song.HLS == "" {
		if alt, err := s.ampGet(ctx, fmt.Sprintf(ampSongAlt, sf, songID)); err == nil {
			if more, err := parseSongsResponse(alt); err == nil && len(more) > 0 {
				song = more[0]
			}
		}
	}
	if song.HLS == "" {
		return &song, ErrNoHLS
	}
	return &song, nil
}

// LookupAlbum resolves a song or album page URL to its tracks in order. For
// a song URL it returns the one song. Album track lists are paginated.
func (s *Session) LookupAlbum(ctx context.Context, pageURL string) ([]Song, error) {
	pu, err := ParsePageURL(pageURL)
	if err != nil {
		return nil, err
	}
	if pu.Kind == "song" {
		song, err := s.Lookup(ctx, pageURL)
		if err != nil && !errors.Is(err, ErrNoHLS) {
			return nil, err
		}
		if song == nil {
			return nil, err
		}
		return []Song{*song}, nil
	}
	sf := s.storefront(pu.Storefront)
	next := fmt.Sprintf(ampAlbumTracks, sf, pu.AlbumID)
	var songs []Song
	for page := 0; next != "" && page < 50; page++ {
		body, err := s.ampGet(ctx, next)
		if err != nil {
			return nil, err
		}
		pageSongs, err := parseSongsResponse(body)
		if err != nil {
			return nil, err
		}
		songs = append(songs, pageSongs...)
		next = nextLink(body)
	}
	if len(songs) == 0 {
		return nil, fmt.Errorf("album %s has no tracks in storefront %s", pu.AlbumID, sf)
	}
	return songs, nil
}

// nextLink returns the absolute URL of the next page of an amp-api response,
// or "".
func nextLink(body []byte) string {
	var page struct {
		Next string `json:"next"`
	}
	if json.Unmarshal(body, &page) != nil || page.Next == "" {
		return ""
	}
	next := page.Next
	if strings.HasPrefix(next, "/") {
		next = ampBase + next
	}
	// Keep extendedAssetUrls on follow-up pages even if Apple's next link
	// dropped it.
	if u, err := url.Parse(next); err == nil {
		q := u.Query()
		if q.Get("extend") == "" {
			q.Set("extend", "extendedAssetUrls")
			u.RawQuery = q.Encode()
		}
		return u.String()
	}
	return next
}

type apiSong struct {
	ID         string `json:"id"`
	Attributes struct {
		Name       string `json:"name"`
		ArtistName string `json:"artistName"`
		AlbumName  string `json:"albumName"`
		PlayParams struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"playParams"`
		ExtendedAssetURLs struct {
			EnhancedHLS string `json:"enhancedHls"`
			DefaultHLS  string `json:"defaultHls"`
		} `json:"extendedAssetUrls"`
	} `json:"attributes"`
}

// parseSongsResponse extracts songs from a catalog songs/albums-tracks
// response. The HLS URL is EnhancedHls, falling back to DefaultHls.
func parseSongsResponse(body []byte) ([]Song, error) {
	var resp struct {
		Data []apiSong `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode catalog response: %w", err)
	}
	songs := make([]Song, 0, len(resp.Data))
	for _, d := range resp.Data {
		a := d.Attributes
		if a.PlayParams.Kind != "" && a.PlayParams.Kind != "song" {
			continue
		}
		id := a.PlayParams.ID
		if id == "" {
			id = d.ID
		}
		hls := a.ExtendedAssetURLs.EnhancedHLS
		if hls == "" {
			hls = a.ExtendedAssetURLs.DefaultHLS
		}
		songs = append(songs, Song{
			ID:     id,
			Name:   a.Name,
			Artist: a.ArtistName,
			Album:  a.AlbumName,
			HLS:    hls,
		})
	}
	return songs, nil
}
