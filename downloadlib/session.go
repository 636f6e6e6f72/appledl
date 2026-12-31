package downloadlib

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Endpoints. The MZPlay.woa host is right in older blog posts but the
// license path is not.
const (
	musicHome   = "https://music.apple.com/%s/home"
	ampSong     = "https://amp-api.music.apple.com/v1/catalog/%s/songs/%s?extend[song]=extendedAssetUrls&l=en-US"
	authBase    = "https://idmsa.apple.com/appleauth/auth"
	signin      = authBase + "/signin"
	trusted     = authBase + "/verify/trusteddevice"
	trustedCode = authBase + "/verify/trusteddevice/securitycode"
	trust2sv    = authBase + "/2sv/trust"
	musicAuth   = "https://authorize.music.apple.com/woa/music/authorize"
	widevine    = "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/fetchWidevineLicense"

	musicOrigin    = "https://music.apple.com"
	ampBase        = "https://amp-api.music.apple.com"
	ampSongAlt     = ampBase + "/v1/catalog/%s/songs/%s?extend=extendedAssetUrls&l=en-US"
	ampAlbumTracks = ampBase + "/v1/catalog/%s/albums/%s/tracks?extend=extendedAssetUrls&limit=300&l=en-US"
	ampAccount     = ampBase + "/v1/me/account?meta=subscription"
	ampAssets      = ampBase + "/v1/play/assets?id=%s&kind=song&includeLicenseUrls=true&hlsEncryption=CBC&hlsProfile=enhancedHls"

	// acquireWebPlaybackLicense is the JSON license exchange the MusicKit web
	// player uses; it is the fallback when fetchWidevineLicense does not answer.
	webPlaybackLicense = "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense"

	userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
)

// Session holds the Apple Music web credentials and caches the anonymous
// developer token. Create one with NewSession, Login or BrowserLogin.
type Session struct {
	// Storefront is the two-letter catalog storefront ("us", "gb", ...).
	Storefront string
	// MediaUserToken proves an Apple Music subscription. It is the value of
	// the music.apple.com media-user-token cookie.
	MediaUserToken string
	// Device is the Widevine L3 device used to obtain content keys. When nil,
	// Download loads it from the WIDEVINE_DEVICE environment variable.
	Device *Device
	// Logger receives debug-level progress messages from downloads. A nil
	// Logger discards them. Never pass secrets (tokens, keys) to it.
	Logger *zap.Logger

	client *http.Client
	jar    http.CookieJar

	mu       sync.Mutex
	devToken string
	devExp   time.Time
}

// httpTransport is the transport newSession clients use; tests replace it to
// route Apple's hosts to a local server. Nil means http.DefaultTransport.
var httpTransport http.RoundTripper

// newSession builds a session with an empty cookie jar and no developer
// token yet.
func newSession() *Session {
	jar, _ := cookiejar.New(nil)
	return &Session{
		Storefront: "us",
		client:     &http.Client{Jar: jar, Transport: httpTransport},
		jar:        jar,
	}
}

// NewSession creates a session for an existing media-user-token (the value of
// the media-user-token cookie on music.apple.com). It fetches and caches the
// anonymous developer token.
//
// An empty mediaUserToken is allowed: Lookup still works, but Download needs a
// subscription token.
func NewSession(ctx context.Context, mediaUserToken string) (*Session, error) {
	s := newSession()
	s.MediaUserToken = strings.TrimSpace(mediaUserToken)
	if _, err := s.ensureDevToken(ctx); err != nil {
		return nil, err
	}
	if s.MediaUserToken != "" {
		if acct, err := s.Account(ctx); err == nil && acct.Storefront != "" {
			s.Storefront = acct.Storefront
		}
	}
	return s, nil
}

// logger returns the session's logger, or a no-op logger when none is set.
func (s *Session) logger() *zap.Logger {
	if s.Logger == nil {
		return zap.NewNop()
	}
	return s.Logger
}

// Account is the subscription summary for the signed-in media-user-token.
type Account struct {
	Storefront string
	Active     bool
}

// APIError reports a non-200 response from Apple.
type APIError struct {
	Op     string
	Status int
	Body   string
}

// Error implements the error interface.
func (e *APIError) Error() string {
	msg := fmt.Sprintf("%s: HTTP %d", e.Op, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

func snippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 240 {
		s = s[:240] + "..."
	}
	return s
}

// Account checks the media-user-token against Apple's account endpoint and
// returns the account's storefront and whether the subscription is active.
func (s *Session) Account(ctx context.Context) (*Account, error) {
	if s.MediaUserToken == "" {
		return nil, errors.New("account: no media-user-token")
	}
	body, err := s.ampGet(ctx, ampAccount)
	if err != nil {
		return nil, err
	}
	var out struct {
		Meta struct {
			Subscription struct {
				Storefront string `json:"storefront"`
				Active     bool   `json:"active"`
			} `json:"subscription"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("account: decode response: %w", err)
	}
	return &Account{
		Storefront: strings.ToLower(out.Meta.Subscription.Storefront),
		Active:     out.Meta.Subscription.Active,
	}, nil
}

// newReq builds a request with the browser-like defaults Apple expects.
func (s *Session) newReq(ctx context.Context, method, rawurl string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawurl, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	return req, nil
}

func doHTTP(client *http.Client, req *http.Request) (*http.Response, []byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp, nil, err
	}
	return resp, body, nil
}

// refreshDevToken drops the cached developer token so the next call fetches a
// fresh one.
func (s *Session) refreshDevToken() {
	s.mu.Lock()
	s.devToken = ""
	s.devExp = time.Time{}
	s.mu.Unlock()
}

// ensureDevToken returns the cached developer token, fetching a new one when
// it is missing or about to expire.
func (s *Session) ensureDevToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.devToken != "" && (s.devExp.IsZero() || time.Now().Before(s.devExp.Add(-10*time.Minute))) {
		return s.devToken, nil
	}
	sf := s.Storefront
	if sf == "" {
		sf = "us"
	}
	tok, err := fetchDeveloperToken(ctx, s.client, sf)
	if err != nil {
		return "", err
	}
	s.devToken = tok
	s.devExp = jwtExpiry(tok)
	return tok, nil
}

// ampGet performs an amp-api GET with the developer token, the
// media-user-token and the Origin header Apple requires. A 401 refreshes the
// developer token once and retries.
func (s *Session) ampGet(ctx context.Context, rawurl string) ([]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		dev, err := s.ensureDevToken(ctx)
		if err != nil {
			return nil, err
		}
		req, err := s.newReq(ctx, http.MethodGet, rawurl, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+dev)
		req.Header.Set("Origin", musicOrigin)
		req.Header.Set("Referer", musicOrigin+"/")
		req.Header.Set("Accept", "application/json")
		if s.MediaUserToken != "" {
			req.Header.Set("Media-User-Token", s.MediaUserToken)
		}
		resp, body, err := doHTTP(s.client, req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			s.refreshDevToken()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, &APIError{Op: rawurl, Status: resp.StatusCode, Body: snippet(body)}
		}
		return body, nil
	}
	return nil, errors.New("amp-api: unauthorized after token refresh")
}

// fetchDeveloperToken finds the anonymous Apple Music developer token: a
// JWT with alg ES256 embedded in the music.apple.com home page or in the
// player JavaScript it loads.
func fetchDeveloperToken(ctx context.Context, client *http.Client, storefront string) (string, error) {
	homeURL := fmt.Sprintf(musicHome, storefront)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, homeURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, body, err := doHTTP(client, req)
	if err != nil {
		return "", fmt.Errorf("developer token: fetch %s: %w", homeURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("developer token: fetch %s: HTTP %d", homeURL, resp.StatusCode)
	}
	if tok := bestDevToken(body); tok != "" {
		return tok, nil
	}

	// The token lives in the player JS bundle Apple's page loads. Prefer the
	// same-origin index bundle, then any other same-origin script.
	base, _ := url.Parse(homeURL)
	var indexScripts, otherScripts []string
	seen := map[string]bool{}
	for _, m := range scriptSrcRE.FindAllSubmatch(body, -1) {
		ref, err := url.Parse(string(m[1]))
		if err != nil {
			continue
		}
		u := base.ResolveReference(ref)
		if u.Host != base.Host || u.Scheme != "https" || seen[u.String()] {
			continue
		}
		seen[u.String()] = true
		if indexScriptRE.MatchString(u.Path) {
			indexScripts = append(indexScripts, u.String())
		} else {
			otherScripts = append(otherScripts, u.String())
		}
	}
	candidates := append(indexScripts, otherScripts...)
	if len(candidates) > 8 {
		candidates = candidates[:8]
	}
	for _, u := range candidates {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", userAgent)
		resp, js, err := doHTTP(client, req)
		if err != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		if tok := bestDevToken(js); tok != "" {
			return tok, nil
		}
	}
	return "", fmt.Errorf("developer token: no ES256 JWT found on %s or its scripts", homeURL)
}

var (
	// devTokenPromptRE is the token shape Apple's pages have historically
	// used: alg and kid first in the JWT header.
	devTokenPromptRE = regexp.MustCompile(`eyJhbGciOiJFUzI1NiIsImtpZCI6[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+`)
	// devTokenRE matches any JWT; candidates are filtered to ES256 tokens.
	devTokenRE    = regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}`)
	scriptSrcRE   = regexp.MustCompile(`<script[^>]+src=["']([^"']+)["']`)
	indexScriptRE = regexp.MustCompile(`/(?:assets/)?index[~\-][^/]+\.js$`)
)

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

func decodeJWTPart(part string) ([]byte, bool) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(part, "="))
	return b, err == nil
}

// bestDevToken picks the developer token from text: an ES256 JWT, preferring
// the "WebPlayKid" token the music.apple.com player configures MusicKit with.
func bestDevToken(text []byte) string {
	var candidates []string
	add := func(s string) {
		for _, c := range candidates {
			if c == s {
				return
			}
		}
		candidates = append(candidates, s)
	}
	for _, m := range devTokenPromptRE.FindAll(text, -1) {
		add(string(m))
	}
	for _, m := range devTokenRE.FindAll(text, -1) {
		add(string(m))
	}
	first := ""
	for _, tok := range candidates {
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			continue
		}
		raw, ok := decodeJWTPart(parts[0])
		if !ok {
			continue
		}
		var h jwtHeader
		if json.Unmarshal(raw, &h) != nil || h.Alg != "ES256" {
			continue
		}
		if h.Kid == "WebPlayKid" {
			return tok
		}
		if first == "" {
			first = tok
		}
	}
	return first
}

// jwtExpiry returns the exp claim of a JWT, or the zero time when absent.
func jwtExpiry(tok string) time.Time {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return time.Time{}
	}
	raw, ok := decodeJWTPart(parts[1])
	if !ok {
		return time.Time{}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp == 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

// fetchBytes GETs a media resource (playlist, segment, init range source).
func (s *Session) fetchBytes(ctx context.Context, rawurl string) ([]byte, error) {
	req, err := s.newReq(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Referer", musicOrigin+"/")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &APIError{Op: rawurl, Status: resp.StatusCode, Body: snippet(body)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<30))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", rawurl, err)
	}
	return data, nil
}
