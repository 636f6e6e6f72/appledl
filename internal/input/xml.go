package input

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"howett.net/plist"

	"github.com/636f6e6e6f72/appledl/internal/model"
)

type track struct {
	Name, Artist, Album, Genre, Location string
	AlbumArtist                          string `plist:"Album Artist"`
	StoreID                              int64  `plist:"Store ID"`
	AppleID                              int64  `plist:"Apple Music Track ID"`
	TrackNumber                          int    `plist:"Track Number"`
	DiscNumber                           int    `plist:"Disc Number"`
	Duration                             int64  `plist:"Total Time"`
}

func xmlTracks(b []byte) ([]model.Song, error) {
	var lib struct {
		Tracks    map[string]track
		Playlists []struct {
			Items []struct {
				ID int `plist:"Track ID"`
			} `plist:"Playlist Items"`
		}
	}
	if _, e := plist.Unmarshal(b, &lib); e != nil {
		return nil, errors.New("invalid Apple XML export")
	}
	var keys []string
	for _, p := range lib.Playlists {
		for _, i := range p.Items {
			keys = append(keys, strconv.Itoa(i.ID))
		}
	}
	if len(lib.Playlists) == 0 {
		keys = slices.Sorted(maps.Keys(lib.Tracks))
	}
	var out []model.Song
	for _, k := range keys {
		t := lib.Tracks[k]
		id := t.StoreID
		if id == 0 {
			id = t.AppleID
		}
		u := t.Location
		if !strings.HasPrefix(u, "https://music.apple.com/") {
			if id <= 0 {
				return nil, errors.New("XML track lacks a catalog ID or Apple Music URL")
			}
			u = fmt.Sprintf("https://music.apple.com/us/song/%d", id)
		}
		out = append(out, model.Song{URL: u, Title: t.Name, Artist: t.Artist, Album: t.Album, AlbumArtist: t.AlbumArtist, Genre: t.Genre, DurationMS: t.Duration, TrackNumber: t.TrackNumber, DiscNumber: t.DiscNumber})
	}
	if len(out) == 0 {
		return nil, empty
	}
	return out, nil
}
