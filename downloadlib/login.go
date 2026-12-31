package downloadlib

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

const (
	// appleWidgetKey is Apple's public sign-in widget key for the Music web
	// player (also sent as X-Apple-OAuth-Client-Id). It is a constant
	// embedded in Apple's own sign-in pages, not a user credential.
	//
	// If /signin answers 401 with a correct password, copy X-Apple-Widget-Key
	// from a DevTools request on idmsa.apple.com and replace this value.
	appleWidgetKey = "d39ba9916b7251055b22c7f910e2ea796ee27eaccffd87cdec2b8d1d8ddea549"

	idmsaOrigin  = "https://idmsa.apple.com"
	idmsaReferer = "https://idmsa.apple.com/"
)

// Login signs in with an Apple ID email and password and returns a Session
// holding the resulting media-user-token.
//
// codeFn supplies the six-digit two-factor code. It is called only when Apple
// answers the password step with 409 (a code is pending). Pass nil for
// accounts that may not need one; a pending code then fails the login.
func Login(ctx context.Context, email, password string, codeFn func() (string, error)) (*Session, error) {
	if strings.TrimSpace(email) == "" || password == "" {
		return nil, errors.New("login: email and password are required")
	}
	s := newSession()
	if _, err := s.ensureDevToken(ctx); err != nil {
		return nil, err
	}

	// Seed the cookie jar with the same cookies a browser would have when it
	// starts the sign-in flow.
	if err := s.seedHomeCookies(ctx); err != nil {
		return nil, err
	}

	if err := s.idmsaSignIn(ctx, email, password, codeFn); err != nil {
		return nil, err
	}

	// The authorize endpoint turns the idmsa session cookies into the
	// music.apple.com media-user-token cookie.
	if err := s.fetchMediaUserToken(ctx); err != nil {
		return nil, err
	}
	tok := s.cookieValue("media-user-token")
	if tok == "" {
		return nil, fmt.Errorf("login: no media-user-token cookie for music.apple.com after authorize; cookies in jar: %s", s.cookieSummary())
	}
	s.MediaUserToken = tok
	if acct, err := s.Account(ctx); err == nil && acct.Storefront != "" {
		s.Storefront = acct.Storefront
	}
	return s, nil
}

func (s *Session) seedHomeCookies(ctx context.Context) error {
	home := fmt.Sprintf(musicHome, s.storefront(""))
	req, err := s.newReq(ctx, http.MethodGet, home, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, body, err := doHTTP(s.client, req)
	if err != nil {
		return fmt.Errorf("login: fetch %s: %w", home, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("login: fetch %s: HTTP %d", home, resp.StatusCode)
	}
	if s.devToken == "" {
		if tok := bestDevToken(body); tok != "" {
			s.mu.Lock()
			s.devToken = tok
			s.devExp = jwtExpiry(tok)
			s.mu.Unlock()
		}
	}
	return nil
}

func (s *Session) idmsaSignIn(ctx context.Context, email, password string, codeFn func() (string, error)) error {
	payload, err := json.Marshal(struct {
		AccountName string `json:"accountName"`
		Password    string `json:"password"`
		RememberMe  bool   `json:"rememberMe"`
	}{email, password, true})
	if err != nil {
		return err
	}
	req, err := s.newReq(ctx, http.MethodPost, signin, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", idmsaOrigin)
	req.Header.Set("Referer", idmsaReferer)
	req.Header.Set("X-Apple-Widget-Key", appleWidgetKey)
	req.Header.Set("X-Apple-OAuth-Client-Id", appleWidgetKey)
	req.Header.Set("X-Apple-OAuth-Client-Type", "firstPartyAuth")
	req.Header.Set("X-Apple-OAuth-Redirect-URI", musicOrigin)
	req.Header.Set("X-Apple-OAuth-Response-Type", "code")
	req.Header.Set("X-Apple-OAuth-Response-Mode", "web_message")

	resp, body, err := doHTTP(s.client, req)
	if err != nil {
		return fmt.Errorf("login: sign in request: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusConflict:
		// A two-factor code is pending.
		return s.verifyTwoFactor(ctx, resp, codeFn)
	case http.StatusUnauthorized, http.StatusForbidden:
		return &APIError{Op: "signin (check the password; if it is correct the widget key may have changed)", Status: resp.StatusCode, Body: snippet(body)}
	default:
		return &APIError{Op: "signin", Status: resp.StatusCode, Body: snippet(body)}
	}
}

func (s *Session) verifyTwoFactor(ctx context.Context, signinResp *http.Response, codeFn func() (string, error)) error {
	sessionID := signinResp.Header.Get("X-Apple-ID-Session-Id")
	if sessionID == "" {
		for _, c := range signinResp.Cookies() {
			if c.Name == "X-Apple-ID-Session-Id" {
				sessionID = c.Value
			}
		}
	}
	if sessionID == "" {
		return errors.New("login: two-factor code required but Apple sent no X-Apple-ID-Session-Id header")
	}
	headers := map[string]string{
		"Accept":                "application/json",
		"Content-Type":          "application/json",
		"X-Apple-ID-Session-Id": sessionID,
		"X-Apple-Widget-Key":    appleWidgetKey,
		"X-Requested-With":      "XMLHttpRequest",
		"Origin":                idmsaOrigin,
		"Referer":               idmsaReferer,
	}

	// Ask Apple to push a code to the trusted devices.
	if err := s.idmsaRequest(ctx, http.MethodPost, trusted, nil, headers, "trusteddevice"); err != nil {
		return err
	}

	if codeFn == nil {
		return errors.New("login: Apple requires a two-factor code but no codeFn was provided")
	}
	code, err := codeFn()
	if err != nil {
		return fmt.Errorf("login: read two-factor code: %w", err)
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return errors.New("login: empty two-factor code")
	}

	// Submit the code.
	type securityCode struct {
		Code string `json:"code"`
	}
	codeBody, err := json.Marshal(struct {
		SecurityCode securityCode `json:"securityCode"`
	}{SecurityCode: securityCode{Code: code}})
	if err != nil {
		return err
	}
	if err := s.idmsaRequest(ctx, http.MethodPost, trustedCode, codeBody, headers, "verify security code"); err != nil {
		return err
	}

	// Trust this session's browser so the authorize step is not challenged.
	return s.idmsaRequest(ctx, http.MethodGet, trust2sv, nil, headers, "2sv/trust")
}

func (s *Session) idmsaRequest(ctx context.Context, method, rawurl string, body []byte, headers map[string]string, what string) error {
	var rdr *bytes.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := s.newReq(ctx, method, rawurl, rdr)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, respBody, err := doHTTP(s.client, req)
	if err != nil {
		return fmt.Errorf("login: %s: %w", what, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &APIError{Op: "login: " + what, Status: resp.StatusCode, Body: snippet(respBody)}
	}
	return nil
}

// fetchMediaUserToken calls authorize.music.apple.com with the signed-in
// idmsa cookies; Apple answers by setting the media-user-token cookie.
func (s *Session) fetchMediaUserToken(ctx context.Context) error {
	req, err := s.newReq(ctx, http.MethodGet, musicAuth, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Referer", musicOrigin+"/")
	resp, body, err := doHTTP(s.client, req)
	if err != nil {
		return fmt.Errorf("login: authorize: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return &APIError{Op: "login: authorize", Status: resp.StatusCode, Body: snippet(body)}
	}
	return nil
}

// cookieValue returns the value of the named cookie that would be sent to
// https://music.apple.com/ (including .music.apple.com cookies).
func (s *Session) cookieValue(name string) string {
	u, _ := url.Parse(musicOrigin + "/")
	for _, c := range s.jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// cookieSummary lists the cookie names and domains visible to
// music.apple.com, for debugging a missing media-user-token.
func (s *Session) cookieSummary() string {
	u, _ := url.Parse(musicOrigin + "/")
	cookies := s.jar.Cookies(u)
	names := make([]string, 0, len(cookies))
	for _, c := range cookies {
		label := c.Name
		if c.Domain != "" {
			label += "@" + c.Domain
		}
		names = append(names, label)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}
