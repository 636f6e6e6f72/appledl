package downloadlib

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBrowserAuthorizeURL(t *testing.T) {
	dev := "eyJhbGciOiJFUzI1NiJ9.eyJpc3MiOiJBTVBXZWJQbGF5In0.c2ln"
	cb := "http://127.0.0.1:41234/"
	raw := browserAuthorizeURL(dev, cb)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	if u.Scheme != "https" || u.Host != "authorize.music.apple.com" || u.Path != "/woa" {
		t.Errorf("authorize URL = %s", raw)
	}
	q := u.Query()
	if q.Get("referrer") != cb {
		t.Errorf("referrer = %q, want %q", q.Get("referrer"), cb)
	}
	decoded, err := base64.StdEncoding.DecodeString(q.Get("a"))
	if err != nil {
		t.Fatalf("a is not base64: %v", err)
	}
	var info map[string]string
	if err := json.Unmarshal(decoded, &info); err != nil {
		t.Fatalf("a payload: %v", err)
	}
	if info["thirdPartyToken"] != dev {
		t.Errorf("thirdPartyToken = %q, want developer token", info["thirdPartyToken"])
	}
}

func TestDecodeBrowserToken(t *testing.T) {
	payload := `{"cid":"12345","itre":"1","musicUserToken":"tok-abc_DEF-123"}`
	b64 := base64.StdEncoding.EncodeToString([]byte(payload))
	for name, in := range map[string]string{
		"raw base64":      b64,
		"hash prefixed":   "#" + b64,
		"token= prefixed": "token=" + b64,
		"whitespace":      "  " + b64 + "\n",
		"raw JSON":        payload,
		"unpadded base64": strings.TrimRight(b64, "="),
	} {
		got, err := decodeBrowserToken(in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got != "tok-abc_DEF-123" {
			t.Errorf("%s: token = %q", name, got)
		}
	}
	for name, in := range map[string]string{
		"empty":           "",
		"not base64":      "!!!!",
		"base64 not JSON": base64.StdEncoding.EncodeToString([]byte("hello")),
		"JSON no token":   `{"cid":"1"}`,
	} {
		if tok, err := decodeBrowserToken(in); err == nil {
			t.Errorf("%s: got %q, want error", name, tok)
		}
	}
}

func TestCookieHelpers(t *testing.T) {
	s := newSession()
	u, _ := url.Parse(musicOrigin + "/")
	s.jar.SetCookies(u, []*http.Cookie{
		{Name: "media-user-token", Value: "secret-token", Domain: ".music.apple.com", Path: "/", Secure: true, HttpOnly: true},
		{Name: "itua", Value: "USA", Domain: ".music.apple.com", Path: "/"},
	})
	if got := s.cookieValue("media-user-token"); got != "secret-token" {
		t.Errorf("cookieValue = %q, want secret-token", got)
	}
	if got := s.cookieValue("missing"); got != "" {
		t.Errorf("cookieValue(missing) = %q", got)
	}
	summary := s.cookieSummary()
	if !strings.Contains(summary, "media-user-token") || !strings.Contains(summary, "itua") {
		t.Errorf("cookieSummary = %q", summary)
	}
	if got := newSession().cookieSummary(); got != "(none)" {
		t.Errorf("empty cookieSummary = %q", got)
	}
}

// buildTkhd makes a tkhd box body (fullbox) with the given version and track id.
func buildTkhd(version byte, trackID uint32) []byte {
	if version == 0 {
		body := make([]byte, 84)
		body[0] = 0
		binary.BigEndian.PutUint32(body[12:16], trackID)
		return box("tkhd", body)
	}
	body := make([]byte, 96)
	body[0] = 1
	binary.BigEndian.PutUint32(body[20:24], trackID)
	return box("tkhd", body)
}

func box(typ string, body []byte) []byte {
	out := make([]byte, 8+len(body))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], body)
	return out
}

func TestFindTrackID(t *testing.T) {
	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A isom"))
	mvhd := box("mvhd", make([]byte, 100))
	tkhd := buildTkhd(0, 1)
	stbl := box("stbl", append(box("stsd", []byte("junk")), buildTkhd(0, 99)...))
	// A tkhd buried deeper than moov/trak (e.g. inside stsd junk) must not be
	// picked: only moov and trak containers are descended into.
	trak := box("trak", append(append([]byte{}, tkhd...), stbl...))
	moof := box("moof", buildTkhd(0, 7))
	moov := box("moov", append(append([]byte{}, mvhd...), trak...))
	file := append(append(append([]byte{}, ftyp...), moov...), moof...)

	if got := findTrackID(file, 0); got != 1 {
		t.Errorf("findTrackID = %d, want 1", got)
	}
	// Version 1 tkhd (64-bit times, track id at offset 20).
	v1 := append(box("moov", box("trak", buildTkhd(1, 4242))), box("ftyp", []byte("M4A "))...)
	if got := findTrackID(v1, 0); got != 4242 {
		t.Errorf("findTrackID(v1) = %d, want 4242", got)
	}
	// No tkhd at all.
	if got := findTrackID(append(ftyp, moov[0:8]...), 0); got != 0 {
		t.Errorf("findTrackID(no trak) = %d, want 0", got)
	}
	// Truncated / garbage input.
	if got := findTrackID([]byte{0, 0, 0, 99, 'm', 'o', 'o', 'v'}, 0); got != 0 {
		t.Errorf("findTrackID(truncated) = %d, want 0", got)
	}

	path := filepath.Join(t.TempDir(), "joined.m4a")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := trackIDFromFile(path); got != 1 {
		t.Errorf("trackIDFromFile = %d, want 1", got)
	}
	if got := trackIDFromFile(filepath.Join(t.TempDir(), "missing.m4a")); got != 0 {
		t.Errorf("trackIDFromFile(missing) = %d, want 0", got)
	}
}

// testDevToken builds an ES256 JWT shaped like Apple's developer token.
func testDevToken(t *testing.T) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": "WebPlayKid"})
	p := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"AMPWebPlay","exp":4102444800}`))
	return base64.RawURLEncoding.EncodeToString(h) + "." + p + ".c2lnbmF0dXJl"
}

// withLoginServer routes every Apple host a session talks to at a local test
// server, keeping the original URLs so cookie domains still behave.
func withLoginServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	target, _ := url.Parse(srv.URL)
	old := httpTransport
	httpTransport = rewriteTransport{target: target}
	t.Cleanup(func() {
		httpTransport = old
		srv.Close()
	})
	return srv
}

// rewriteTransport sends every request to target regardless of the host in
// the URL, so https://music.apple.com/... reaches the httptest server while
// the cookie jar still sees the real host.
type rewriteTransport struct{ target *url.URL }

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.URL.Scheme = rt.target.Scheme
	r.URL.Host = rt.target.Host
	r.Host = rt.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func TestLoginFullFlowWithTwoFactor(t *testing.T) {
	devTok := testDevToken(t)
	var calls []string
	codeCalled := false
	withLoginServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/us/home":
			if r.Method != http.MethodGet {
				t.Errorf("home: method %s", r.Method)
			}
			http.SetCookie(w, &http.Cookie{Name: "geo", Value: "US", Path: "/"})
			_, _ = w.Write([]byte(`<html><script>var t="` + devTok + `";</script></html>`))
		case "/appleauth/auth/signin":
			if r.Header.Get("X-Apple-Widget-Key") != appleWidgetKey ||
				r.Header.Get("X-Apple-OAuth-Client-Id") != appleWidgetKey ||
				r.Header.Get("X-Apple-OAuth-Client-Type") != "firstPartyAuth" ||
				r.Header.Get("Origin") != idmsaOrigin || r.Header.Get("Referer") != idmsaReferer {
				t.Errorf("signin headers: %v", r.Header)
			}
			var body struct {
				AccountName string `json:"accountName"`
				Password    string `json:"password"`
				RememberMe  bool   `json:"rememberMe"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("signin body: %v", err)
			}
			if body.AccountName != "user@example.com" || body.Password != "hunter2" || !body.RememberMe {
				t.Errorf("signin body = %+v", body)
			}
			if codeCalled {
				t.Error("codeFn was called before Apple asked for a code")
			}
			w.Header().Set("X-Apple-ID-Session-Id", "SESS-42")
			w.WriteHeader(http.StatusConflict)
		case "/appleauth/auth/verify/trusteddevice":
			if r.Method != http.MethodPost || r.Header.Get("X-Apple-ID-Session-Id") != "SESS-42" ||
				r.Header.Get("X-Apple-Widget-Key") != appleWidgetKey {
				t.Errorf("trusteddevice headers: %s %v", r.Method, r.Header)
			}
			if codeCalled {
				t.Error("codeFn called before Apple was asked to push a code")
			}
			w.WriteHeader(http.StatusNoContent)
		case "/appleauth/auth/verify/trusteddevice/securitycode":
			if r.Method != http.MethodPost || r.Header.Get("X-Apple-ID-Session-Id") != "SESS-42" ||
				r.Header.Get("X-Apple-Widget-Key") != appleWidgetKey {
				t.Errorf("securitycode headers: %s %v", r.Method, r.Header)
			}
			var body struct {
				SecurityCode struct {
					Code string `json:"code"`
				} `json:"securityCode"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.SecurityCode.Code != "654321" {
				t.Errorf("securitycode body = %+v (err %v)", body, err)
			}
			w.WriteHeader(http.StatusNoContent)
		case "/appleauth/auth/2sv/trust":
			if r.Method != http.MethodGet || r.Header.Get("X-Apple-ID-Session-Id") != "SESS-42" ||
				r.Header.Get("X-Apple-Widget-Key") != appleWidgetKey {
				t.Errorf("2sv/trust headers: %s %v", r.Method, r.Header)
			}
			w.WriteHeader(http.StatusNoContent)
		case "/woa/music/authorize":
			// Apple sets the media-user-token cookie for music.apple.com.
			w.Header().Set("Set-Cookie", "media-user-token=MUT-123; Domain=.music.apple.com; Path=/; Secure; HttpOnly")
			_, _ = w.Write([]byte("<html>authorized</html>"))
		case "/v1/me/account":
			if got := r.Header.Get("Media-User-Token"); got != "MUT-123" {
				t.Errorf("account Media-User-Token = %q", got)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer "+devTok {
				t.Errorf("account Authorization = %q", got)
			}
			if got := r.Header.Get("Origin"); got != musicOrigin {
				t.Errorf("account Origin = %q", got)
			}
			_, _ = w.Write([]byte(`{"meta":{"subscription":{"storefront":"gb","active":true}}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	codeFn := func() (string, error) {
		codeCalled = true
		calls = append(calls, "codeFn")
		return "654321", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Login(ctx, "user@example.com", "hunter2", codeFn)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if sess.MediaUserToken != "MUT-123" {
		t.Errorf("MediaUserToken = %q, want MUT-123", sess.MediaUserToken)
	}
	if sess.Storefront != "gb" {
		t.Errorf("Storefront = %q, want gb", sess.Storefront)
	}
	wantCalls := []string{
		"GET /us/home",
		"GET /us/home",
		"POST /appleauth/auth/signin",
		"POST /appleauth/auth/verify/trusteddevice",
		"codeFn",
		"POST /appleauth/auth/verify/trusteddevice/securitycode",
		"GET /appleauth/auth/2sv/trust",
		"GET /woa/music/authorize",
		"GET /v1/me/account",
	}
	if strings.Join(calls, " | ") != strings.Join(wantCalls, " | ") {
		t.Errorf("call order:\n got: %v\nwant: %v", calls, wantCalls)
	}
}

func TestLoginWithoutTwoFactor(t *testing.T) {
	codeCalled := false
	withLoginServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/us/home":
			_, _ = w.Write([]byte(`<html>t=` + testDevToken(t) + `</html>`))
		case "/appleauth/auth/signin":
			w.WriteHeader(http.StatusOK)
		case "/woa/music/authorize":
			w.Header().Set("Set-Cookie", "media-user-token=MUT-OK; Domain=.music.apple.com; Path=/; HttpOnly")
			_, _ = w.Write([]byte("<html>ok</html>"))
		case "/v1/me/account":
			_, _ = w.Write([]byte(`{"meta":{"subscription":{"storefront":"US","active":true}}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Login(ctx, "user@example.com", "pw", func() (string, error) {
		codeCalled = true
		return "", nil
	})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if codeCalled {
		t.Error("codeFn was called although Apple answered 200")
	}
	if sess.MediaUserToken != "MUT-OK" || sess.Storefront != "us" {
		t.Errorf("session = token %q storefront %q", sess.MediaUserToken, sess.Storefront)
	}
}

func TestLoginBadPassword(t *testing.T) {
	codeCalled := false
	withLoginServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/us/home":
			_, _ = w.Write([]byte(`t=` + testDevToken(t)))
		case "/appleauth/auth/signin":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"serviceErrors":[{"code":"-20101","message":"Incorrect"}]}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Login(ctx, "user@example.com", "wrong", func() (string, error) {
		codeCalled = true
		return "1", nil
	})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("Login error = %v, want APIError 401", err)
	}
	if !strings.Contains(err.Error(), "widget key") || !strings.Contains(err.Error(), "Incorrect") {
		t.Errorf("error message should mention the password and widget key: %v", err)
	}
	if codeCalled {
		t.Error("codeFn must not be called for a 401")
	}
}

func TestLoginTwoFactorCodeError(t *testing.T) {
	securityCodeRequests := 0
	withLoginServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/us/home":
			_, _ = w.Write([]byte(`t=` + testDevToken(t)))
		case "/appleauth/auth/signin":
			w.Header().Set("X-Apple-ID-Session-Id", "SESS-9")
			w.WriteHeader(http.StatusConflict)
		case "/appleauth/auth/verify/trusteddevice":
			w.WriteHeader(http.StatusNoContent)
		case "/appleauth/auth/verify/trusteddevice/securitycode":
			securityCodeRequests++
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := Login(ctx, "user@example.com", "pw", func() (string, error) {
		return "", errors.New("cancelled")
	})
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("Login error = %v, want the codeFn error", err)
	}
	if securityCodeRequests != 0 {
		t.Errorf("securitycode was submitted %d times after codeFn failed", securityCodeRequests)
	}
}

func TestLoginRequiresCredentials(t *testing.T) {
	if _, err := Login(context.Background(), "", "pw", nil); err == nil {
		t.Error("empty email should fail")
	}
	if _, err := Login(context.Background(), "a@b.c", "", nil); err == nil {
		t.Error("empty password should fail")
	}
}
