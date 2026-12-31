package downloadlib

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
)

// Download resolves pageURL to a song and writes it to
// ./<Artist> - <Name>.m4a, returning the path written.
func (s *Session) Download(ctx context.Context, pageURL string) (string, error) {
	song, err := s.Lookup(ctx, pageURL)
	if err != nil {
		return "", err
	}
	return s.DownloadSong(ctx, song, "")
}

// DownloadTo downloads the song at pageURL to destPath, returning the path
// written. If destPath is an existing directory (or ends in a path separator)
// the file is placed inside it as <Artist> - <Name>.m4a; otherwise destPath is
// used as the file name.
func (s *Session) DownloadTo(ctx context.Context, pageURL, destPath string) (string, error) {
	song, err := s.Lookup(ctx, pageURL)
	if err != nil {
		return "", err
	}
	return s.DownloadSong(ctx, song, destPath)
}

// DownloadSong downloads an already-resolved song. destPath follows the same
// rules as DownloadTo; an empty destPath writes <Artist> - <Name>.m4a in the
// current directory.
func (s *Session) DownloadSong(ctx context.Context, song *Song, destPath string) (string, error) {
	if song == nil {
		return "", errors.New("download: nil song")
	}
	if song.HLS == "" {
		return "", ErrNoHLS
	}
	dest, err := resolveDestPath(song, destPath)
	if err != nil {
		return "", err
	}

	tmpDir, err := os.MkdirTemp("", "musicdl-")
	if err != nil {
		return "", fmt.Errorf("download: temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	joined := filepath.Join(tmpDir, "joined.m4a")
	wv, err := s.assembleStream(ctx, song, joined)
	if err != nil {
		return "", err
	}
	if wv == nil {
		// Not encrypted: there is nothing to decrypt.
		if err := installFile(joined, dest); err != nil {
			return "", err
		}
		return dest, nil
	}
	return s.decryptStream(ctx, song, joined, wv, tmpDir, dest)
}

// ErrNoWidevineKey reports an encrypted stream whose playlists only carry
// FairPlay key signaling, so no Widevine license can be requested.
var ErrNoWidevineKey = errors.New("stream is encrypted but has no Widevine key")

// loadMediaPlaylist fetches an HLS playlist (master or media) and returns the
// parsed media playlist, following the first #EXT-X-STREAM-INF variant when
// the URL serves a master playlist.
func (s *Session) loadMediaPlaylist(ctx context.Context, hlsURL string) (*MediaPlaylist, error) {
	data, err := s.fetchBytes(ctx, hlsURL)
	if err != nil {
		return nil, fmt.Errorf("fetch playlist: %w", err)
	}
	base, mediaData := hlsURL, data
	if bytes.Contains(data, []byte("#EXT-X-STREAM-INF")) {
		master, err := ParseMasterPlaylist(hlsURL, data)
		if err != nil {
			return nil, err
		}
		variant, err := master.First()
		if err != nil {
			return nil, err
		}
		base = variant.URL
		if mediaData, err = s.fetchBytes(ctx, variant.URL); err != nil {
			return nil, fmt.Errorf("fetch media playlist: %w", err)
		}
	}
	return ParseMediaPlaylist(base, mediaData)
}

// assetHLSURL asks Apple's play-assets endpoint for the HLS stream the
// MusicKit web player uses for a song.
func (s *Session) assetHLSURL(ctx context.Context, songID string) (string, error) {
	body, err := s.ampGet(ctx, fmt.Sprintf(ampAssets, url.QueryEscape(songID)))
	if err != nil {
		return "", err
	}
	var resp struct {
		Results struct {
			Assets []struct {
				URL string `json:"url"`
			} `json:"assets"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("play assets: decode response: %w", err)
	}
	for _, a := range resp.Results.Assets {
		if a.URL != "" {
			return a.URL, nil
		}
	}
	return "", errors.New("play assets: response has no HLS URL")
}

// selectPlaylist loads the song's HLS playlist and its Widevine key. Some
// catalog enhancedHls streams carry only FairPlay key signaling; for those
// the play-assets stream (which does carry a Widevine PSSH) is tried.
// A nil WidevineKey with no error means the stream is unencrypted.
func (s *Session) selectPlaylist(ctx context.Context, song *Song) (*MediaPlaylist, *WidevineKey, error) {
	pl, err := s.loadMediaPlaylist(ctx, song.HLS)
	if err != nil {
		return nil, nil, fmt.Errorf("download: %w", err)
	}
	wv, err := pl.Widevine()
	if err != nil {
		return nil, nil, fmt.Errorf("download: %w", err)
	}
	if wv != nil || len(pl.Keys) == 0 {
		return pl, wv, nil
	}
	// Encrypted, but no Widevine key in the catalog stream.
	if s.MediaUserToken != "" {
		if alt, aerr := s.assetHLSURL(ctx, song.ID); aerr == nil && alt != "" && alt != song.HLS {
			s.logger().Debug("catalog stream has no Widevine key, trying play-assets stream",
				zap.String("song_id", song.ID), zap.String("stream_url", alt))
			if pl2, err2 := s.loadMediaPlaylist(ctx, alt); err2 == nil {
				if wv2, ew := pl2.Widevine(); ew == nil && wv2 != nil {
					return pl2, wv2, nil
				}
			}
		}
	}
	return nil, nil, fmt.Errorf("download: %w", ErrNoWidevineKey)
}

// assembleStream downloads the HLS stream for song, concatenating the init
// segment and all media segments into dst. It returns the Widevine key
// description, or nil when the playlist carries no encryption.
func (s *Session) assembleStream(ctx context.Context, song *Song, dst string) (*WidevineKey, error) {
	playlist, wv, err := s.selectPlaylist(ctx, song)
	if err != nil {
		return nil, err
	}

	out, err := os.Create(dst)
	if err != nil {
		return nil, fmt.Errorf("download: create %s: %w", dst, err)
	}
	defer out.Close()

	// Byte-range playlists reference one resource many times, so each resource
	// is fetched once and sliced.
	cache := make(map[string][]byte)
	writeSeg := func(seg Segment) error {
		b, ok := cache[seg.URL]
		if !ok {
			b, err = s.fetchBytes(ctx, seg.URL)
			if err != nil {
				return err
			}
			cache[seg.URL] = b
		}
		if seg.Range != nil {
			start, end := seg.Range.Offset, seg.Range.Offset+seg.Range.Length
			if start < 0 || end < start || end > int64(len(b)) {
				return fmt.Errorf("byte range %d+%d is outside %s (%d bytes)", start, seg.Range.Length, seg.URL, len(b))
			}
			b = b[start:end]
		}
		_, err := out.Write(b)
		return err
	}

	if playlist.Init != nil {
		if err := writeSeg(*playlist.Init); err != nil {
			return nil, fmt.Errorf("download: init segment: %w", err)
		}
	}
	total := len(playlist.Segments)
	for i, seg := range playlist.Segments {
		if err := writeSeg(seg); err != nil {
			return nil, fmt.Errorf("download: segment %d/%d: %w", i+1, total, err)
		}
		s.logger().Debug("segment downloaded", zap.Int("segment", i+1), zap.Int("total", total))
	}
	if err := out.Close(); err != nil {
		return nil, fmt.Errorf("download: write %s: %w", dst, err)
	}
	return wv, nil
}

// decryptStream fetches the content key and runs mp4decrypt over joined,
// installing the result at dest.
func (s *Session) decryptStream(ctx context.Context, song *Song, joined string, wv *WidevineKey, tmpDir, dest string) (string, error) {
	if s.MediaUserToken == "" {
		return "", errors.New("download: no media-user-token; sign in or set APPLE_MEDIA_USER_TOKEN")
	}
	dev, err := s.widevineDevice()
	if err != nil {
		return "", err
	}
	key, kid, err := s.obtainContentKey(ctx, song, wv, dev)
	if err != nil {
		return "", err
	}

	// Apple's enhanced-HLS streams encrypt the first fragment with a fixed
	// prefetch key and the rest with the licensed key. mp4decrypt uses one key
	// per track, so re-encrypt the prefetch samples under the licensed key.
	if init, err := readInitInfo(joined); err == nil && init.usesPrefetchKey() {
		n, err := rekeyPrefetchFragments(joined, init, key)
		if err != nil {
			return "", fmt.Errorf("download: re-key prefetch samples: %w", err)
		}
		s.logger().Debug("re-keyed prefetch samples to the licensed key", zap.Int("samples", n))
	}

	keyHex := hex.EncodeToString(key)
	args := []string{"--key", hex.EncodeToString(kid[:]) + ":" + keyHex}
	// Bento4 matches a key either by KID or by decimal track id. Apple's
	// init segments declare an all-zero default_KID, so also pass the track id.
	if tid := trackIDFromFile(joined); tid != 0 {
		args = append(args, "--key", strconv.FormatUint(uint64(tid), 10)+":"+keyHex)
	}
	decrypted := filepath.Join(tmpDir, "decrypted.m4a")
	args = append(args, joined, decrypted)

	bin, err := exec.LookPath("mp4decrypt")
	if err != nil {
		return "", errors.New("download: mp4decrypt not found in PATH; install Bento4 (brew install bento4)")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("download: mp4decrypt: %w: %s", err, strings.TrimSpace(string(output)))
	}
	if fi, err := os.Stat(decrypted); err != nil || fi.Size() == 0 {
		return "", fmt.Errorf("download: mp4decrypt produced no output: %s", strings.TrimSpace(string(output)))
	}
	if err := installFile(decrypted, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// widevineDevice returns s.Device, loading it from WIDEVINE_DEVICE on first
// use when it was not supplied.
func (s *Session) widevineDevice() (*Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Device != nil {
		return s.Device, nil
	}
	path := os.Getenv("WIDEVINE_DEVICE")
	if path == "" {
		return nil, errors.New("download: no Widevine device: set Session.Device or the WIDEVINE_DEVICE environment variable to a .wvd file")
	}
	dev, err := LoadDevice(path)
	if err != nil {
		return nil, fmt.Errorf("download: %w", err)
	}
	s.Device = dev
	return dev, nil
}

// obtainContentKey asks Apple for the license. Apple has accepted RSA-PSS
// signed requests (what pywidevine sends); PKCS#1 v1.5 is retried if the first
// attempt fails.
func (s *Session) obtainContentKey(ctx context.Context, song *Song, wv *WidevineKey, dev *Device) (key []byte, kid [16]byte, err error) {
	pssh, err := ParsePSSH(wv.PSSH)
	if err != nil {
		return nil, kid, fmt.Errorf("download: %w", err)
	}
	kid = pssh.KeyIDs[0]
	var lastErr error
	for _, scheme := range []SignatureScheme{SignaturePSS, SignaturePKCS1v15} {
		challenge, _, err := BuildLicenseRequest(dev, pssh, time.Now(), scheme)
		if err != nil {
			return nil, kid, fmt.Errorf("download: %w", err)
		}
		lic, err := s.exchangeLicense(ctx, song, wv, challenge)
		if err != nil {
			lastErr = fmt.Errorf("%s signature: %w", scheme, err)
			s.logger().Debug("license request rejected, trying next signature scheme",
				zap.String("signature_scheme", scheme.String()), zap.Error(err))
			continue
		}
		// The license keys are encrypted under a session key bound to the
		// exact LicenseRequest bytes that were sent.
		request, err := signedMessagePayload(challenge)
		if err != nil {
			lastErr = err
			continue
		}
		ck, err := lic.ContentKey(dev, request)
		if err != nil {
			lastErr = fmt.Errorf("%s signature: %w", scheme, err)
			s.logger().Debug("license key unwrap failed",
				zap.String("signature_scheme", scheme.String()), zap.Error(err))
			continue
		}
		if ck.KeyID != ([16]byte{}) {
			kid = ck.KeyID
		}
		return ck.Key, kid, nil
	}
	return nil, kid, fmt.Errorf("download: license: %w", lastErr)
}

// exchangeLicense posts the license challenge and returns the parsed keys.
// The raw SignedMessage goes to fetchWidevineLicense first; if that endpoint
// does not answer with a license, the JSON challenge wrapper on
// acquireWebPlaybackLicense (what the MusicKit web player uses) is tried.
func (s *Session) exchangeLicense(ctx context.Context, song *Song, wv *WidevineKey, challenge []byte) (*License, error) {
	rawKeys, rawErr := s.fetchLicenseRaw(ctx, challenge)
	if rawErr == nil {
		return rawKeys, nil
	}
	s.logger().Debug("fetchWidevineLicense failed, trying acquireWebPlaybackLicense", zap.Error(rawErr))
	keys, err := s.fetchLicenseJSON(ctx, song.ID, wv, challenge)
	if err == nil {
		return keys, nil
	}
	return nil, fmt.Errorf("%v; fallback also failed: %w", rawErr, err)
}

// addMusicHeaders sets the headers Apple's MZPlay endpoints expect for a
// signed-in request.
func (s *Session) addMusicHeaders(req *http.Request) error {
	dev, err := s.ensureDevToken(req.Context())
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+dev)
	req.Header.Set("Origin", musicOrigin)
	req.Header.Set("Referer", musicOrigin+"/")
	req.Header.Set("Media-User-Token", s.MediaUserToken)
	req.Header.Set("X-Apple-Music-User-Token", s.MediaUserToken)
	req.Header.Set("Cookie", "media-user-token="+s.MediaUserToken)
	return nil
}

// fetchLicenseRaw posts the SignedMessage unchanged to fetchWidevineLicense,
// as the raw-body form of the license endpoint expects.
func (s *Session) fetchLicenseRaw(ctx context.Context, challenge []byte) (*License, error) {
	req, err := s.newReq(ctx, http.MethodPost, widevine, bytes.NewReader(challenge))
	if err != nil {
		return nil, err
	}
	if err := s.addMusicHeaders(req); err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "*/*")
	resp, body, err := doHTTP(s.client, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Op: "fetchWidevineLicense", Status: resp.StatusCode, Body: snippet(body)}
	}
	return decodeLicenseBody(body)
}

// licenseRequestBody builds the JSON license exchange body. It is kept in one
// place so the shape can be adjusted if Apple changes it.
func licenseRequestBody(songID string, wv *WidevineKey, challenge []byte) ([]byte, error) {
	return json.Marshal(struct {
		Challenge     string `json:"challenge"`
		KeySystem     string `json:"key-system"`
		URI           string `json:"uri"`
		AdamID        string `json:"adamId"`
		IsLibrary     bool   `json:"isLibrary"`
		UserInitiated bool   `json:"user-initiated"`
	}{
		Challenge:     base64.StdEncoding.EncodeToString(challenge),
		KeySystem:     "com.widevine.alpha",
		URI:           wv.URI,
		AdamID:        songID,
		IsLibrary:     false,
		UserInitiated: true,
	})
}

// fetchLicenseJSON posts the base64 challenge in Apple's JSON license wrapper
// to acquireWebPlaybackLicense.
func (s *Session) fetchLicenseJSON(ctx context.Context, songID string, wv *WidevineKey, challenge []byte) (*License, error) {
	payload, err := licenseRequestBody(songID, wv, challenge)
	if err != nil {
		return nil, err
	}
	req, err := s.newReq(ctx, http.MethodPost, webPlaybackLicense, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	if err := s.addMusicHeaders(req); err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Apple-Renewal", "true")
	resp, body, err := doHTTP(s.client, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Op: "acquireWebPlaybackLicense", Status: resp.StatusCode, Body: snippet(body)}
	}
	var env struct {
		Status          *int   `json:"status"`
		CustomerMessage string `json:"customerMessage"`
		License         string `json:"license"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("acquireWebPlaybackLicense: decode response: %w", err)
	}
	if env.Status != nil && *env.Status != 0 {
		return nil, fmt.Errorf("acquireWebPlaybackLicense: status %d: %s", *env.Status, snippet(body))
	}
	if env.License == "" {
		return nil, fmt.Errorf("acquireWebPlaybackLicense: response has no license: %s", snippet(body))
	}
	return decodeLicenseBody(bytes.TrimSpace(body))
}

// resolveDestPath applies the destPath rules: empty means the default file
// name in the current directory, an existing directory (or a path ending in a
// separator) receives the default file name, anything else is the file name.
func resolveDestPath(song *Song, destPath string) (string, error) {
	name := defaultFileName(song)
	switch {
	case destPath == "":
		return name, nil
	case strings.HasSuffix(destPath, string(os.PathSeparator)) || strings.HasSuffix(destPath, "/"):
		return filepath.Join(destPath, name), nil
	}
	if fi, err := os.Stat(destPath); err == nil && fi.IsDir() {
		return filepath.Join(destPath, name), nil
	}
	return destPath, nil
}

// defaultFileName is "<Artist> - <Name>.m4a", sanitised for the filesystem,
// falling back to the song id.
func defaultFileName(song *Song) string {
	artist, name := sanitizeFileName(song.Artist), sanitizeFileName(song.Name)
	var base string
	switch {
	case artist != "" && name != "":
		base = artist + " - " + name
	case name != "":
		base = name
	case artist != "":
		base = artist
	default:
		base = song.ID
	}
	if base == "" {
		base = "song"
	}
	return base + ".m4a"
}

func sanitizeFileName(s string) string {
	r := strings.NewReplacer("/", "-", ":", "-", "\\", "-", "\x00", "")
	s = strings.TrimSpace(r.Replace(s))
	if runes := []rune(s); len(runes) > 120 {
		s = strings.TrimSpace(string(runes[:120]))
	}
	return s
}

// installFile moves src into place at dest, creating parent directories and
// copying across filesystems.
func installFile(src, dest string) error {
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("download: create %s: %w", dir, err)
		}
	}
	if err := os.Rename(src, dest); err == nil {
		return nil
	}
	// Different filesystem: copy then remove.
	if err := copyFile(src, dest); err != nil {
		return fmt.Errorf("download: write %s: %w", dest, err)
	}
	_ = os.Remove(src)
	return nil
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// readInitInfo parses the encryption parameters of an fMP4 file's init
// segment.
func readInitInfo(path string) (*mp4Init, error) {
	data, err := initSegmentFromFile(path)
	if err != nil {
		return nil, err
	}
	return parseInitSegment(data)
}

// trackIDFromFile returns the first track id in the file's moov/trak/tkhd box,
// or 0 when it cannot be read.
func trackIDFromFile(path string) uint32 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	head := make([]byte, 1<<20)
	n, _ := io.ReadFull(f, head)
	return findTrackID(head[:n], 0)
}

func findTrackID(b []byte, depth int) uint32 {
	if depth > 4 {
		return 0
	}
	for len(b) >= 8 {
		size := uint64(binary.BigEndian.Uint32(b[0:4]))
		typ := string(b[4:8])
		hdr := uint64(8)
		if size == 1 {
			if len(b) < 16 {
				return 0
			}
			size = binary.BigEndian.Uint64(b[8:16])
			hdr = 16
		} else if size == 0 {
			size = uint64(len(b))
		}
		if size < hdr || size > uint64(len(b)) {
			return 0
		}
		body := b[hdr:size]
		switch typ {
		case "moov", "trak":
			if id := findTrackID(body, depth+1); id != 0 {
				return id
			}
		case "tkhd":
			if len(body) >= 4 {
				switch body[0] {
				case 0:
					if len(body) >= 16 {
						return binary.BigEndian.Uint32(body[12:16])
					}
				case 1:
					if len(body) >= 24 {
						return binary.BigEndian.Uint32(body[20:24])
					}
				}
			}
			return 0
		}
		b = b[size:]
	}
	return 0
}
