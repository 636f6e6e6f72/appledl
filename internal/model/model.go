package model

// Song is one catalog track: its catalog ID, metadata and share URL.
type Song struct {
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	AlbumArtist string `json:"albumArtist,omitempty"`
	ISRC        string `json:"isrc,omitempty"`
	Genre       string `json:"genre,omitempty"`
	ReleaseDate string `json:"releaseDate,omitempty"`
	DurationMS  int64  `json:"durationMS,omitempty"`
	TrackNumber int    `json:"trackNumber,omitempty"`
	DiscNumber  int    `json:"discNumber,omitempty"`
	Explicit    bool   `json:"explicit"`
	ArtworkURL  string `json:"artworkURL,omitempty"`
	URL         string `json:"url"`
}

// Playlist is a resolved song, album or playlist and the songs it contains.
type Playlist struct {
	ID, Name, Description, Curator, URL, ArtworkURL string
	Songs                                           []Song
}
