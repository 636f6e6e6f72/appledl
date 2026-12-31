package downloadlib

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParsePageURL(t *testing.T) {
	cases := []struct {
		url  string
		want PageURL
	}{
		{
			"https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509",
			PageURL{Storefront: "us", Kind: "song", ID: "1817609509", AlbumID: "1817609404"},
		},
		{
			"https://music.apple.com/gb/album/the-art-of-loving/1817609404?i=1817609509&uo=4",
			PageURL{Storefront: "gb", Kind: "song", ID: "1817609509", AlbumID: "1817609404"},
		},
		{
			"https://music.apple.com/us/song/man-i-need/1817609509",
			PageURL{Storefront: "us", Kind: "song", ID: "1817609509"},
		},
		{
			"https://music.apple.com/song/man-i-need/1817609509",
			PageURL{Storefront: "us", Kind: "song", ID: "1817609509"},
		},
		{
			"https://music.apple.com/us/album/the-art-of-loving/1817609404",
			PageURL{Storefront: "us", Kind: "album", ID: "1817609404", AlbumID: "1817609404"},
		},
		{
			"https://music.apple.com/jp/album/1817609404",
			PageURL{Storefront: "jp", Kind: "album", ID: "1817609404", AlbumID: "1817609404"},
		},
		{
			"https://geo.music.apple.com/fr/album/x/1817609404?l=en&i=42",
			PageURL{Storefront: "fr", Kind: "song", ID: "42", AlbumID: "1817609404"},
		},
	}
	for _, tc := range cases {
		got, err := ParsePageURL(tc.url)
		if err != nil {
			t.Errorf("ParsePageURL(%q): %v", tc.url, err)
			continue
		}
		if *got != tc.want {
			t.Errorf("ParsePageURL(%q) = %+v, want %+v", tc.url, *got, tc.want)
		}
	}

	bad := []string{
		"",
		"not a url at all ://",
		"https://example.com/us/album/x/1817609404",
		"https://music.apple.com/",
		"https://music.apple.com/us/home",
		"https://music.apple.com/us/playlist/my-list/pl.123",
		"https://music.apple.com/us/album/no-id-here",
		"https://music.apple.com/us/album/x/1817609404?i=abc",
	}
	for _, u := range bad {
		if pu, err := ParsePageURL(u); err == nil {
			t.Errorf("ParsePageURL(%q) = %+v, want error", u, pu)
		}
	}
}

const testSongResponse = `{
  "data": [
    {
      "id": "1817609509",
      "type": "songs",
      "attributes": {
        "name": "Man I Need",
        "artistName": "Olivia Dean",
        "albumName": "The Art of Loving",
        "playParams": {"id": "1817609509", "kind": "song"},
        "extendedAssetUrls": {
          "enhancedHls": "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/enhanced.m3u8",
          "defaultHls": "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/default.m3u8",
          "lightweight": "https://streamingaudio.itunes.apple.com/x.m4p"
        }
      }
    }
  ]
}`

func TestParseSongsResponse(t *testing.T) {
	songs, err := parseSongsResponse([]byte(testSongResponse))
	if err != nil {
		t.Fatalf("parseSongsResponse: %v", err)
	}
	if len(songs) != 1 {
		t.Fatalf("got %d songs, want 1", len(songs))
	}
	s := songs[0]
	if s.ID != "1817609509" || s.Name != "Man I Need" || s.Artist != "Olivia Dean" || s.Album != "The Art of Loving" {
		t.Errorf("song = %+v", s)
	}
	if s.HLS != "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/enhanced.m3u8" {
		t.Errorf("HLS = %q, want EnhancedHls", s.HLS)
	}
}

func TestParseSongsResponseFallbacks(t *testing.T) {
	// DefaultHls is used when EnhancedHls is absent; capitalised keys and a
	// differing playParams.id are honoured.
	body := `{"data":[{"id":"111","attributes":{"name":"Track","artistName":"Artist","albumName":"Album",
		"playParams":{"id":"222","kind":"song"},
		"extendedAssetUrls":{"EnhancedHls":"","DefaultHls":"https://aod.itunes.apple.com/default.m3u8"}}}]}`
	songs, err := parseSongsResponse([]byte(body))
	if err != nil {
		t.Fatalf("parseSongsResponse: %v", err)
	}
	if len(songs) != 1 {
		t.Fatalf("got %d songs", len(songs))
	}
	if songs[0].ID != "222" {
		t.Errorf("ID = %q, want playParams.id 222", songs[0].ID)
	}
	if songs[0].HLS != "https://aod.itunes.apple.com/default.m3u8" {
		t.Errorf("HLS = %q, want DefaultHls", songs[0].HLS)
	}

	// No extendedAssetUrls at all: the song comes back with an empty HLS.
	songs, err = parseSongsResponse([]byte(`{"data":[{"id":"5","attributes":{"name":"No Stream","playParams":{"id":"5","kind":"song"}}}]}`))
	if err != nil || len(songs) != 1 || songs[0].HLS != "" {
		t.Errorf("no-HLS song = %+v, %v", songs, err)
	}

	// Non-song entries are skipped.
	songs, err = parseSongsResponse([]byte(`{"data":[{"id":"9","attributes":{"name":"Video","playParams":{"kind":"musicVideo"}}}]}`))
	if err != nil || len(songs) != 0 {
		t.Errorf("music video = %+v, %v", songs, err)
	}

	if _, err := parseSongsResponse([]byte(`not json`)); err == nil {
		t.Error("invalid JSON should fail")
	}
}

func TestNextLink(t *testing.T) {
	if got := nextLink([]byte(`{"data":[]}`)); got != "" {
		t.Errorf("nextLink without next = %q", got)
	}
	got := nextLink([]byte(`{"next":"/v1/catalog/us/albums/1/tracks?l=en-US&offset=300&limit=300"}`))
	if !strings.HasPrefix(got, ampBase+"/v1/catalog/us/albums/1/tracks?") {
		t.Fatalf("nextLink = %q", got)
	}
	if !strings.Contains(got, "extend=extendedAssetUrls") {
		t.Errorf("nextLink = %q, want extend=extendedAssetUrls added", got)
	}
	abs := nextLink([]byte(`{"next":"https://amp-api.music.apple.com/v1/catalog/us/albums/1/tracks?offset=600&extend=extendedAssetUrls"}`))
	if !strings.HasPrefix(abs, ampBase+"/v1/catalog/us/albums/1/tracks?offset=600") {
		t.Errorf("absolute nextLink = %q", abs)
	}
	if strings.Count(abs, "extend=") != 1 {
		t.Errorf("nextLink duplicated extend: %q", abs)
	}
}

func TestDefaultFileName(t *testing.T) {
	cases := []struct {
		song Song
		want string
	}{
		{Song{ID: "1", Artist: "Olivia Dean", Name: "Man I Need"}, "Olivia Dean - Man I Need.m4a"},
		{Song{ID: "1", Artist: "AC/DC", Name: "Back: In Black"}, "AC-DC - Back- In Black.m4a"},
		{Song{ID: "1", Name: "  Solo  "}, "Solo.m4a"},
		{Song{ID: "12345"}, "12345.m4a"},
	}
	for _, tc := range cases {
		if got := defaultFileName(&tc.song); got != tc.want {
			t.Errorf("defaultFileName(%+v) = %q, want %q", tc.song, got, tc.want)
		}
	}
	long := Song{Artist: strings.Repeat("a", 200), Name: "n"}
	if got := defaultFileName(&long); len(got) > 132 {
		t.Errorf("long file name not truncated: %d bytes", len(got))
	}
}

func TestBestDevToken(t *testing.T) {
	header := func(h map[string]string) string {
		b, _ := json.Marshal(h)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"AMPWebPlay","exp":1802456356}`))
	webPlay := header(map[string]string{"typ": "JWT", "alg": "ES256", "kid": "WebPlayKid"}) + "." + payload + ".sigWebPlay"
	other := header(map[string]string{"typ": "JWT", "alg": "ES256", "kid": "LT2ZDZSXNQ"}) + "." + payload + ".sigOther"
	rs256 := header(map[string]string{"alg": "RS256", "kid": "WebPlayKid"}) + "." + payload + ".sigRS"
	legacy := header(map[string]string{"alg": "ES256", "kid": "WebPlayKid"}) + "." + payload + ".sigLegacy"

	// The WebPlayKid ES256 token wins even if it appears after another one.
	text := `var a="` + rs256 + `",b="` + other + `",c="` + webPlay + `"`
	if got := bestDevToken([]byte(text)); got != webPlay {
		t.Errorf("bestDevToken = %q, want WebPlayKid token", got)
	}
	// A non-WebPlayKid ES256 token is still accepted.
	if got := bestDevToken([]byte(`x="` + other + `"`)); got != other {
		t.Errorf("bestDevToken(other) = %q", got)
	}
	// RS256 tokens are not developer tokens.
	if got := bestDevToken([]byte(`x="` + rs256 + `"`)); got != "" {
		t.Errorf("bestDevToken(rs256) = %q, want empty", got)
	}
	// The legacy alg-first header (the prompt's regex shape) is accepted.
	if got := bestDevToken([]byte(`t=` + legacy + `&`)); got != legacy {
		t.Errorf("bestDevToken(legacy) = %q, want %q", got, legacy)
	}
	if got := bestDevToken([]byte("no tokens here")); got != "" {
		t.Errorf("bestDevToken(no tokens) = %q", got)
	}

	exp := jwtExpiry(webPlay)
	if want := time.Unix(1802456356, 0); !exp.Equal(want) {
		t.Errorf("jwtExpiry = %v, want %v", exp, want)
	}
	if !jwtExpiry("garbage").IsZero() {
		t.Error("jwtExpiry(garbage) should be zero")
	}
}
