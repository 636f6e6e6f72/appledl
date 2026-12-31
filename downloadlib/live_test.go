//go:build live

// Live tests hit music.apple.com and the HLS CDN; they need network access
// but no Apple ID, media-user-token or Widevine device. Run with:
//
//	go test -tags live ./downloadlib -run TestLive -v

package downloadlib

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap/zaptest"
)

const liveSongURL = "https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509"

func TestLiveLookup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := NewSession(ctx, "")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	song, err := s.Lookup(ctx, liveSongURL)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	t.Logf("song: %+v", *song)
	if song.ID != "1817609509" || song.Name != "Man I Need" || song.Artist != "Olivia Dean" || song.Album == "" {
		t.Errorf("unexpected song metadata: %+v", *song)
	}
	if song.HLS == "" {
		t.Fatal("no HLS URL")
	}

	// A /song/ URL resolves to the same song.
	bySongURL, err := s.Lookup(ctx, "https://music.apple.com/us/song/man-i-need/1817609509")
	if err != nil {
		t.Fatalf("Lookup(/song/ URL): %v", err)
	}
	if bySongURL.ID != song.ID || bySongURL.HLS != song.HLS {
		t.Errorf("/song/ URL gave %+v", *bySongURL)
	}
}

func TestLiveLookupAlbum(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := NewSession(ctx, "")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	songs, err := s.LookupAlbum(ctx, "https://music.apple.com/us/album/the-art-of-loving/1817609404")
	if err != nil {
		t.Fatalf("LookupAlbum: %v", err)
	}
	withHLS := 0
	for _, song := range songs {
		if song.HLS != "" {
			withHLS++
		}
	}
	t.Logf("album tracks: %d, with HLS: %d", len(songs), withHLS)
	if len(songs) != 12 {
		t.Errorf("got %d tracks, want 12", len(songs))
	}
	if withHLS == 0 {
		t.Error("no album track has an HLS URL")
	}
}

// TestLiveAssembleStream downloads and concatenates the HLS stream without
// decrypting it, then checks the result looks like a fragmented MP4.
func TestLiveAssembleStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	s, err := NewSession(ctx, "")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	song, err := s.Lookup(ctx, liveSongURL)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "joined.m4a")
	s.Logger = zaptest.NewLogger(t)
	wv, err := s.assembleStream(ctx, song, dst)
	if err != nil {
		t.Fatalf("assembleStream: %v", err)
	}
	if wv == nil {
		t.Fatal("no Widevine key in the playlist")
	}
	t.Logf("key id %x, pssh %d bytes, uri %s", wv.KeyID, len(wv.PSSH), wv.URI)
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("joined size: %d bytes", fi.Size())
	if fi.Size() < 1<<20 {
		t.Errorf("joined file is only %d bytes", fi.Size())
	}
	head := make([]byte, 12)
	f, _ := os.Open(dst)
	_, _ = f.Read(head)
	f.Close()
	if string(head[4:8]) != "ftyp" {
		t.Errorf("joined file does not start with ftyp: %x", head)
	}
	if tid := trackIDFromFile(dst); tid == 0 {
		t.Error("trackIDFromFile found no track id in the init segment")
	}
}

// TestLiveDownloadWithoutToken checks that a download without a subscription
// token fails at the license step with a clear error rather than hanging.
func TestLiveDownloadWithoutToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	s, err := NewSession(ctx, "")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	s.Device = testDevice(t)
	_, err = s.DownloadTo(ctx, liveSongURL, t.TempDir())
	t.Logf("DownloadTo without token: %v", err)
	if err == nil {
		t.Fatal("expected an error without a media-user-token")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("license step timed out: %v", err)
	}
}

// TestLiveLicenseExchangeWithFakeToken sends a real SignedMessage license
// request to Apple with a fake media-user-token. fetchWidevineLicense is
// expected to fall through to acquireWebPlaybackLicense, which answers with
// Apple's "session has ended" status. This proves the request pipeline runs
// end to end up to the account check.
func TestLiveLicenseExchangeWithFakeToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s, err := NewSession(ctx, "fake-token-for-license-pipeline-test")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	s.Device = testDevice(t)
	s.Logger = zaptest.NewLogger(t)
	out := t.TempDir()
	_, err = s.DownloadTo(ctx, liveSongURL, out)
	t.Logf("DownloadTo with fake token: %v", err)
	if err == nil {
		t.Fatal("expected the license step to fail with a fake token")
	}
	if !strings.Contains(err.Error(), "acquireWebPlaybackLicense") {
		t.Errorf("error does not mention the license endpoint: %v", err)
	}
	entries, _ := os.ReadDir(out)
	if len(entries) != 0 {
		t.Errorf("failed download left files behind: %v", entries)
	}
}

// TestLiveDownload downloads a full-length track, decrypts it and checks the
// result. It needs a working media-user-token in APPLE_MEDIA_USER_TOKEN (or
// the token saved by the CLI); the bundled test device is used.
func TestLiveDownload(t *testing.T) {
	tok := os.Getenv("APPLE_MEDIA_USER_TOKEN")
	if tok == "" {
		t.Skip("APPLE_MEDIA_USER_TOKEN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	s, err := NewSession(ctx, tok)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	s.Device = testDevice(t)
	s.Logger = zaptest.NewLogger(t)
	out := t.TempDir()
	path, err := s.DownloadTo(ctx, liveSongURL, out)
	if err != nil {
		t.Fatalf("DownloadTo: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("downloaded %s (%d bytes)", path, fi.Size())
	if fi.Size() < 4<<20 {
		t.Errorf("decrypted file is only %d bytes; expected a full-length track", fi.Size())
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	head := make([]byte, 12)
	if _, err := f.Read(head); err != nil || string(head[4:8]) != "ftyp" {
		t.Errorf("output does not start with an ftyp box: %x (%v)", head, err)
	}
}

// TestLiveConcurrentDownloads shares one Session across parallel downloads,
// the way a multi-worker CLI uses it. Run with -race to check the Session is
// safe to share.
func TestLiveConcurrentDownloads(t *testing.T) {
	tok := os.Getenv("APPLE_MEDIA_USER_TOKEN")
	if tok == "" {
		t.Skip("APPLE_MEDIA_USER_TOKEN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	s, err := NewSession(ctx, tok)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	s.Device = testDevice(t)
	urls := []string{
		liveSongURL,
		"https://music.apple.com/us/song/new-rules/1228739609",
	}
	out := t.TempDir()
	errs := make(chan error, len(urls))
	paths := make(chan string, len(urls))
	for _, u := range urls {
		go func(u string) {
			p, err := s.DownloadTo(ctx, u, out)
			paths <- p
			errs <- err
		}(u)
	}
	for range urls {
		if err := <-errs; err != nil {
			t.Errorf("concurrent DownloadTo: %v", err)
		}
	}
	for range urls {
		p := <-paths
		if p == "" {
			continue
		}
		if fi, err := os.Stat(p); err != nil || fi.Size() < 4<<20 {
			t.Errorf("%s: missing or too small (%v)", p, err)
		}
	}
}
