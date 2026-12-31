package downloadlib

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// musicAuthorizeWoa is the MusicKit web authorization page. Opened with a
// third-party token payload it sends the browser through Apple's normal sign-in
// (activate.apple.com -> idmsa.apple.com) and then redirects back to the
// referrer URL with the music user token in the fragment.
const musicAuthorizeWoa = "https://authorize.music.apple.com/woa"

// BrowserLogin signs in with the account holder's default browser.
//
// It starts a listener on 127.0.0.1 and opens the browser there. The page hands
// off to Apple's MusicKit web authorization flow (authorize.music.apple.com ->
// activate.apple.com -> idmsa.apple.com). After the Apple ID, password and any
// two-factor prompt, Apple redirects back to the local page with the music user
// token in the URL fragment. That token is the value of the media-user-token
// cookie, and it is checked against Apple's account endpoint before returning.
func BrowserLogin(ctx context.Context) (*Session, error) {
	s := newSession()
	dev, err := s.ensureDevToken(ctx)
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("browser login: listen on localhost: %w", err)
	}
	defer ln.Close()
	callback := "http://" + ln.Addr().String() + "/"
	authURL := browserAuthorizeURL(dev, callback)

	tokenCh := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = landingTmpl.Execute(w, authURL)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil {
			http.Error(w, "could not read token", http.StatusBadRequest)
			return
		}
		tok, err := decodeBrowserToken(string(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case tokenCh <- tok:
		default:
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "Signed in. You can close this tab and return to Terminal.")
	})
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	fmt.Fprintf(os.Stderr, "Sign in to Apple Music in your browser.\n"+
		"  If a browser window does not open, visit: %s\n"+
		"  Sign in with your Apple ID, then click Continue/Approve if Apple asks.\n", callback)
	if err := openBrowser(callback); err != nil {
		fmt.Fprintf(os.Stderr, "  (could not open the default browser automatically: %v)\n", err)
	}

	var token string
	select {
	case token = <-tokenCh:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	s.MediaUserToken = token
	acct, err := s.Account(ctx)
	if err != nil {
		return nil, fmt.Errorf("browser login: Apple returned a token but the account endpoint rejected it: %w", err)
	}
	if acct.Storefront != "" {
		s.Storefront = acct.Storefront
	}
	if !acct.Active {
		fmt.Fprintln(os.Stderr, "Warning: Apple reports no active Apple Music subscription for this Apple ID; full tracks may fail.")
	}
	return s, nil
}

// browserAuthorizeURL builds the authorize.music.apple.com/woa URL. The `a`
// parameter is base64(JSON third-party info) whose thirdPartyToken is the
// developer token Apple will activate; `referrer` is where Apple sends the
// browser back to with the token in the fragment.
func browserAuthorizeURL(devToken, callback string) string {
	info, _ := json.Marshal(map[string]string{
		"thirdPartyName":  "musicdl",
		"thirdPartyToken": devToken,
	})
	q := url.Values{}
	q.Set("a", base64.StdEncoding.EncodeToString(info))
	q.Set("referrer", callback)
	return musicAuthorizeWoa + "?" + q.Encode()
}

// decodeBrowserToken pulls musicUserToken out of the base64 JSON fragment
// Apple appends to the callback URL ({"cid":..,"itre":..,"musicUserToken":..}).
func decodeBrowserToken(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "#")
	raw = strings.TrimPrefix(raw, "token=")
	if raw == "" {
		return "", errors.New("empty token payload")
	}
	payload := []byte(raw)
	if !strings.HasPrefix(raw, "{") {
		var decoded []byte
		var ok bool
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if b, err := enc.DecodeString(strings.TrimRight(raw, "=")); err == nil {
				decoded, ok = b, true
				break
			}
		}
		if !ok {
			return "", errors.New("token payload is not base64")
		}
		payload = decoded
	}
	var p struct {
		MusicUserToken string `json:"musicUserToken"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", fmt.Errorf("token payload is not JSON: %w", err)
	}
	if p.MusicUserToken == "" {
		return "", errors.New("token payload has no musicUserToken")
	}
	return p.MusicUserToken, nil
}

func openBrowser(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

var landingTmpl = template.Must(template.New("landing").Parse(`<!doctype html>
<html>
<head><meta charset="utf-8"><title>Sign in to Apple Music</title></head>
<body>
<p id="status">Opening Apple sign-in…</p>
<p><a id="go" href="{{.}}">Continue to Apple sign-in</a></p>
<script>
(function () {
  var status = document.getElementById("status");
  var hash = location.hash ? location.hash.slice(1) : "";
  if (!hash) {
    location.replace(document.getElementById("go").href);
    return;
  }
  status.textContent = "Finishing sign-in…";
  fetch("/token", {method: "POST", body: hash})
    .then(function (r) { return r.text().then(function (t) { return {ok: r.ok, text: t}; }); })
    .then(function (res) {
      status.textContent = res.ok ? "Signed in. You can close this tab and return to Terminal." : ("Sign-in failed: " + res.text);
    })
    .catch(function (e) { status.textContent = "Sign-in failed: " + e; });
})();
</script>
</body>
</html>
`))
