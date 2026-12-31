package apple

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/636f6e6e6f72/appledl/internal/model"
)

type link struct{ Title string }

func names(links []link) string {
	var a []string
	for _, v := range links {
		a = append(a, v.Title)
	}
	return strings.Join(a, ", ")
}

type item struct {
	Title, ArtistName, Artists, Album, ReleaseDate, ISRC, Genre, QuaternaryTitle string
	SubtitleLinks, TertiaryLinks                                                 []link
	TrackCount                                                                   *int
	Duration                                                                     int64
	TrackNumber, DiscNumber                                                      int
	ShowExplicitBadge                                                            bool
	ContentDescriptor                                                            struct {
		Kind, URL   string
		Identifiers struct{ StoreAdamID string }
	}
	Artwork                     struct{ Dictionary struct{ URL string } }
	ModalPresentationDescriptor struct{ ParagraphText string }
}

func (i item) artwork() string {
	raw := strings.NewReplacer("{w}", "600", "{h}", "600", "{f}", "jpg").Replace(i.Artwork.Dictionary.URL)
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || !strings.HasSuffix(u.Host, ".mzstatic.com") {
		return ""
	}
	return raw
}

type section struct {
	ItemKind, Next string
	Items          []item
}
type page struct {
	Data []struct{ Data struct{ Sections []section } }
}

var server = regexp.MustCompile(`(?s)<script[^>]*id=["']serialized-server-data["'][^>]*>(.*?)</script>`)
var schema = regexp.MustCompile(`(?s)<script[^>]*type=["']application/ld\+json["'][^>]*>(.*?)</script>`)

func (c *Client) resolvePages(ctx context.Context, r Resource) (model.Playlist, error) {
	var p model.Playlist
	var header item
	var tracks []item
	seen := map[string]bool{}
	for next := r.URL; next != ""; {
		if seen[next] || len(seen) >= 100 {
			return p, errors.New("pagination loop or limit exceeded")
		}
		seen[next] = true
		body, err := c.fetch(ctx, next)
		if err != nil {
			return p, err
		}
		m := server.FindSubmatch(body)
		var doc page
		if m == nil || json.Unmarshal(m[1], &doc) != nil || len(doc.Data) == 0 {
			return p, errors.New("public metadata unavailable")
		}
		next = ""
		for _, s := range doc.Data[0].Data.Sections {
			switch s.ItemKind {
			case "containerDetailHeaderLockup", "songDetailHeader":
				if len(seen) == 1 && len(s.Items) > 0 {
					header = s.Items[0]
					if s.ItemKind == "songDetailHeader" {
						tracks = []item{header}
					}
				}
			case "trackLockup":
				tracks = append(tracks, s.Items...)
				if s.Next != "" && r.Kind != "song" {
					base, _ := url.Parse(r.URL)
					u, err := base.Parse(s.Next)
					if err != nil {
						return p, invalid
					}
					ref, err := Parse(u.String())
					if err != nil || ref.Store != r.Store || ref.ID != r.ID || ref.Kind != r.Kind {
						return p, errors.New("invalid continuation URL")
					}
					next = u.String()
				}
			}
		}

		if next == "" {
			return expand(r, header, tracks, body)
		}
	}
	return p, invalid
}

func expand(r Resource, header item, tracks []item, body []byte) (model.Playlist, error) {
	p := model.Playlist{
		ID:          r.ID,
		Name:        header.Title,
		Curator:     names(header.SubtitleLinks),
		URL:         r.URL,
		ArtworkURL:  header.artwork(),
		Description: header.ModalPresentationDescriptor.ParagraphText,
	}
	if r.Kind != "song" {
		if header.ContentDescriptor.Identifiers.StoreAdamID != r.ID || header.ContentDescriptor.Kind != r.Kind {
			return p, errors.New("collection identity mismatch")
		}
		if n := header.TrackCount; n != nil && *n != len(tracks) {
			return p, fmt.Errorf("incomplete %s: expected %d tracks, received %d", r.Kind, *n, len(tracks))
		}
	}
	for _, i := range tracks {
		d := i.ContentDescriptor
		id := d.Identifiers.StoreAdamID
		if r.Kind == "song" && id != r.ID {
			continue
		}
		ref, e := Parse(d.URL)
		if e != nil || ref.Store != r.Store || ref.Kind != "song" || ref.ID != id || d.Kind != "song" {
			return p, errors.New("invalid track identity or share URL")
		}
		song := model.Song{
			ID:          id,
			Title:       strings.TrimSpace(i.Title),
			Artist:      strings.TrimSpace(cmp.Or(i.ArtistName, i.Artists, names(i.SubtitleLinks))),
			Album:       cmp.Or(i.Album, names(i.TertiaryLinks)),
			ArtworkURL:  i.artwork(),
			URL:         ref.URL,
			DurationMS:  i.Duration,
			TrackNumber: i.TrackNumber,
			DiscNumber:  i.DiscNumber,
			Explicit:    i.ShowExplicitBadge,
			ISRC:        i.ISRC,
			Genre:       i.Genre,
			ReleaseDate: i.ReleaseDate,
		}
		if header.ContentDescriptor.Kind == "album" {
			song.Album = p.Name
			song.AlbumArtist = p.Curator
			song.ArtworkURL = cmp.Or(song.ArtworkURL, p.ArtworkURL)
			if g, _, ok := strings.Cut(header.QuaternaryTitle, "·"); ok {
				song.Genre = cmp.Or(song.Genre, strings.TrimSpace(g))
			}
		}
		if song.Title == "" || song.Artist == "" {
			return p, fmt.Errorf("missing title or artist for %s", id)
		}
		if r.Kind == "song" {
			for _, v := range schema.FindAllSubmatch(body, -1) {
				var ld struct{ URL, DatePublished, TimeRequired string }
				if json.Unmarshal(v[1], &ld) != nil {
					continue
				}
				if x, err := Parse(ld.URL); err == nil && x.Kind == "song" && x.ID == id {
					song.ReleaseDate = cmp.Or(ld.DatePublished, song.ReleaseDate)
					if t, e := time.ParseDuration(strings.ToLower(strings.TrimPrefix(ld.TimeRequired, "PT"))); e == nil && song.DurationMS == 0 {
						song.DurationMS = t.Milliseconds()
					}
				}
			}
			p.Name = song.Title
		}
		p.Songs = append(p.Songs, song)
	}
	if len(p.Songs) == 0 && (r.Kind == "song" || header.TrackCount == nil) {
		return p, errors.New("no matching public tracks")
	}
	return p, nil
}
