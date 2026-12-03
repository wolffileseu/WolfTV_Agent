package main

/* ------------------------- Twitch authorization -----------------------------
 *
 * Connecting Twitch without hand-made curl calls:
 *
 *   panel  "Connect with Twitch": GET /twitch/auth/url -> the browser goes to
 *          Twitch -> Twitch redirects to the panel with ?code -> the panel
 *          POSTs it to /twitch/auth -> the agent exchanges it (it holds the
 *          client secret), checks the scopes and applies the token live.
 *   console "twitch login": same flow with redirect http://localhost:3000,
 *          caught by a short-lived listener on 127.0.0.1:3000 -- the redirect
 *          URL most setups already registered in their Twitch app.
 *
 * Client ID / secret can be entered in the panel too (POST /twitch/auth/app).
 * Everything is stored in twitch-auth.json next to config.json (0600); its
 * values win over the twitch_* keys of config.json, which is never rewritten.
 * A stored token turns the Twitch integration on even if twitch_enabled is
 * false.
 */

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const twitchScopes = "channel:manage:broadcast chat:read chat:edit clips:edit"

// twitchAuthFile is twitch-auth.json.
type twitchAuthFile struct {
	ClientID     string   `json:"client_id,omitempty"`
	ClientSecret string   `json:"client_secret,omitempty"`
	RefreshToken string   `json:"refresh_token,omitempty"`
	Login        string   `json:"login,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	SavedAt      string   `json:"saved_at,omitempty"`
}

var twitchAuthMu sync.Mutex

func twitchAuthPath() string { return filepath.Join(filepath.Dir(configPath), "twitch-auth.json") }

func loadTwitchAuth() twitchAuthFile {
	var a twitchAuthFile
	if b, err := os.ReadFile(twitchAuthPath()); err == nil {
		if json.Unmarshal(b, &a) != nil {
			log.Printf("twitch: %s is invalid -- ignored", twitchAuthPath())
			return twitchAuthFile{}
		}
	}
	return a
}

func saveTwitchAuth(a twitchAuthFile) error {
	a.SavedAt = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.MarshalIndent(a, "", "  ")
	tmp := twitchAuthPath() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, twitchAuthPath())
}

// twitchCreds returns the effective client id, secret and refresh token:
// twitch-auth.json first, config.json otherwise.
func twitchCreds() (id, secret, refresh string, fromFile bool) {
	a := loadTwitchAuth()
	id, secret, refresh = cfg.TwitchClientID, cfg.TwitchClientSecret, cfg.TwitchRefreshToken
	if a.ClientID != "" {
		if a.ClientID != id {
			refresh = "" // a token belongs to its app
		}
		id, secret = a.ClientID, a.ClientSecret
	}
	if a.RefreshToken != "" {
		refresh, fromFile = a.RefreshToken, true
	}
	return
}

// applyTwitchCreds builds or updates the live Twitch client with new
// credentials, without a restart, and reconnects the chat.
func applyTwitchCreds(id, secret, refresh string) {
	twitchAuthMu.Lock()
	defer twitchAuthMu.Unlock()
	if twitch == nil {
		twitch = &twitchClient{tr: newHTTPTransport(), clientID: id, secret: secret,
			refreshToken: refresh, broadcasterID: cfg.TwitchBroadcasterID}
		log.Println("twitch: enabled (connected via the panel / console)")
	} else {
		twitch.mu.Lock()
		twitch.clientID, twitch.secret, twitch.refreshToken = id, secret, refresh
		twitch.accessToken, twitch.tokenExpiry, twitch.disabled = "", time.Time{}, false
		twitch.broadcasterID = cfg.TwitchBroadcasterID // "" -> resolved again
		twitch.lastTitleKey = ""
		twitch.mu.Unlock()
		log.Println("twitch: new token applied")
	}
	goGuarded("twitch-init", twitch.init)
	chatTwitchKick()
}

/* --------------------------------- OAuth ---------------------------------- */

var twitchStates = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

func newTwitchState() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	s := hex.EncodeToString(b)
	twitchStates.Lock()
	for k, t := range twitchStates.m {
		if time.Since(t) > 15*time.Minute {
			delete(twitchStates.m, k)
		}
	}
	twitchStates.m[s] = time.Now()
	twitchStates.Unlock()
	return s
}

func takeTwitchState(s string) bool {
	twitchStates.Lock()
	defer twitchStates.Unlock()
	t, ok := twitchStates.m[s]
	delete(twitchStates.m, s)
	return ok && time.Since(t) <= 15*time.Minute
}

func twitchAuthorizeURL(clientID, redirect, state string) string {
	q := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {redirect},
		"response_type": {"code"},
		"scope":         {twitchScopes},
		"state":         {state},
		"force_verify":  {"true"},
	}
	return "https://id.twitch.tv/oauth2/authorize?" + q.Encode()
}

// twitchTokenEndpoint is swapped by tests.
var twitchTokenEndpoint = "https://id.twitch.tv/oauth2/token"
var twitchValidateEndpoint = "https://id.twitch.tv/oauth2/validate"

// exchangeTwitchCode trades an authorization code for tokens.
func exchangeTwitchCode(clientID, secret, code, redirect string) (access, refresh string, err error) {
	form := url.Values{"client_id": {clientID}, "client_secret": {secret}, "code": {code},
		"grant_type": {"authorization_code"}, "redirect_uri": {redirect}}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).PostForm(twitchTokenEndpoint, form)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var r struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Message      string `json:"message"`
	}
	_ = json.Unmarshal(body, &r)
	if resp.StatusCode != 200 || r.RefreshToken == "" {
		msg := r.Message
		if msg == "" {
			msg = resp.Status
		}
		if lm := strings.ToLower(msg); strings.Contains(lm, "client secret") || strings.Contains(lm, "invalid client") {
			msg += " -- check client ID and secret (dev.twitch.tv/console/apps)"
		} else if strings.Contains(strings.ToLower(msg), "authorization code") {
			msg += " -- the code is single-use and expires after a few minutes: connect again"
		} else if strings.Contains(strings.ToLower(msg), "redirect") {
			msg += " -- the redirect URL must be listed in your Twitch app"
		}
		return "", "", fmt.Errorf("Twitch refused the code: %s", msg)
	}
	return r.AccessToken, r.RefreshToken, nil
}

// validateTwitchToken returns the token's login and scopes.
func validateTwitchToken(access string) (string, []string, error) {
	req, _ := http.NewRequest("GET", twitchValidateEndpoint, nil)
	req.Header.Set("Authorization", "OAuth "+access)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	var v struct {
		Login  string   `json:"login"`
		Scopes []string `json:"scopes"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&v) != nil {
		return "", nil, fmt.Errorf("token check: HTTP %d", resp.StatusCode)
	}
	return v.Login, v.Scopes, nil
}

// completeTwitchAuth exchanges the code, stores and applies the token.
func completeTwitchAuth(code, redirect string) (twitchAuthFile, error) {
	id, secret, _, _ := twitchCreds()
	if id == "" || secret == "" {
		return twitchAuthFile{}, errors.New("no Twitch client ID / secret -- enter them first")
	}
	access, refresh, err := exchangeTwitchCode(id, secret, code, redirect)
	if err != nil {
		return twitchAuthFile{}, err
	}
	login, scopes, err := validateTwitchToken(access)
	if err != nil {
		return twitchAuthFile{}, err
	}
	a := loadTwitchAuth()
	if a.ClientID == "" {
		a.ClientID, a.ClientSecret = id, secret
	}
	a.RefreshToken, a.Login, a.Scopes = refresh, login, scopes
	if err := saveTwitchAuth(a); err != nil {
		return twitchAuthFile{}, fmt.Errorf("could not save %s: %v", twitchAuthPath(), err)
	}
	log.Printf("twitch: connected as %s (scopes %s), saved to %s", login, strings.Join(scopes, " "), twitchAuthPath())
	applyTwitchCreds(a.ClientID, a.ClientSecret, a.RefreshToken)
	return a, nil
}

/* ---------------------------------- HTTP ---------------------------------- */

// GET /twitch/auth/url?redirect_uri=... -> {"url": "https://id.twitch.tv/..."}
func handleTwitchAuthURL(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	redirect := r.URL.Query().Get("redirect_uri")
	if u, err := url.Parse(redirect); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		writeJSON(w, 400, map[string]string{"error": "redirect_uri must be an http(s) URL"})
		return
	}
	id, _, _, _ := twitchCreds()
	if id == "" {
		writeJSON(w, 409, map[string]string{"error": "no Twitch client ID yet -- enter client ID and secret first"})
		return
	}
	writeJSON(w, 200, map[string]any{"url": twitchAuthorizeURL(id, redirect, newTwitchState()), "scopes": twitchScopes})
}

// POST /twitch/auth {"code","state","redirect_uri"}
func handleTwitchAuth(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	var req struct {
		Code        string `json:"code"`
		State       string `json:"state"`
		RedirectURI string `json:"redirect_uri"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req) != nil || req.Code == "" {
		writeJSON(w, 400, map[string]string{"error": `POST {"code","state","redirect_uri"}`})
		return
	}
	if !takeTwitchState(req.State) {
		writeJSON(w, 400, map[string]string{"error": "unknown or expired login attempt -- start again"})
		return
	}
	a, err := completeTwitchAuth(req.Code, req.RedirectURI)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "login": a.Login, "scopes": a.Scopes})
}

// POST /twitch/auth/app {"client_id","client_secret"}
func handleTwitchAuthApp(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	var req struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req) != nil {
		writeJSON(w, 400, map[string]string{"error": `POST {"client_id","client_secret"}`})
		return
	}
	req.ClientID, req.ClientSecret = strings.TrimSpace(req.ClientID), strings.TrimSpace(req.ClientSecret)
	if len(req.ClientID) < 10 || len(req.ClientSecret) < 10 || strings.ContainsAny(req.ClientID+req.ClientSecret, " \"'\\") {
		writeJSON(w, 400, map[string]string{"error": "client ID and secret look wrong (copy them from dev.twitch.tv/console/apps)"})
		return
	}
	twitchAuthMu.Lock()
	a := loadTwitchAuth()
	if a.ClientID != req.ClientID {
		a.RefreshToken, a.Login, a.Scopes = "", "", nil // the old token belongs to the old app
	}
	a.ClientID, a.ClientSecret = req.ClientID, req.ClientSecret
	err := saveTwitchAuth(a)
	twitchAuthMu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	log.Println("twitch: client ID / secret updated via the panel -- connect Twitch next")
	writeJSON(w, 200, map[string]any{"ok": true})
}

// twitchAuthInfo is merged into /twitch/status.
func twitchAuthInfo() map[string]any {
	id, secret, refresh, fromFile := twitchCreds()
	a := loadTwitchAuth()
	src := "config.json"
	if fromFile {
		src = "twitch-auth.json"
	}
	m := map[string]any{"client_id_set": id != "" && secret != "", "token_set": refresh != "", "token_source": src,
		"client_id": id}
	if fromFile {
		m["login"], m["scopes"], m["saved_at"] = a.Login, a.Scopes, a.SavedAt
	}
	return m
}

/* -------------------------------- console --------------------------------- */

const twitchLocalRedirect = "http://localhost:3000"

// consoleTwitchLogin: "twitch login" -- opens the browser on this machine and
// catches Twitch's redirect on 127.0.0.1:3000.
func consoleTwitchLogin(say func(string, ...any)) {
	id, secret, _, _ := twitchCreds()
	if id == "" || secret == "" {
		say("twitch login: no client ID / secret -- set twitch_client_id/twitch_client_secret in config.json or enter them in the panel (System)")
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:3000")
	if err != nil {
		say("twitch login: port 3000 is busy (%v) -- use the panel's Connect button instead", err)
		return
	}
	state := newTwitchState()
	authURL := twitchAuthorizeURL(id, twitchLocalRedirect, state)
	type result struct {
		a   twitchAuthFile
		err error
	}
	done := make(chan result, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code") == "" && q.Get("error") == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var res result
		switch {
		case q.Get("error") != "":
			res.err = fmt.Errorf("Twitch: %s %s", q.Get("error"), q.Get("error_description"))
		case !takeTwitchState(q.Get("state")):
			res.err = errors.New("unknown or expired login attempt")
		default:
			res.a, res.err = completeTwitchAuth(q.Get("code"), twitchLocalRedirect)
		}
		if res.err != nil {
			fmt.Fprintf(w, "<h2>WolfTV: Twitch not connected</h2><p>%s</p>", htmlEscape(res.err.Error()))
		} else {
			fmt.Fprintf(w, "<h2>WolfTV: Twitch connected as %s</h2><p>You can close this tab.</p>", htmlEscape(res.a.Login))
		}
		select {
		case done <- res:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	say("twitch login: opening your browser -- log in as the CHANNEL account and click Authorize.")
	say("If no browser opens, open this URL on this PC:\n%s", authURL)
	say("(The Twitch app needs %s as an OAuth Redirect URL.)", twitchLocalRedirect)
	openBrowser(authURL)
	select {
	case res := <-done:
		if res.err != nil {
			say("twitch login: FAILED -- %v", res.err)
			return
		}
		say("twitch login: connected as %s (%s) -- applied, no restart needed", res.a.Login, strings.Join(res.a.Scopes, " "))
	case <-time.After(5 * time.Minute):
		say("twitch login: timed out after 5 minutes -- run it again")
	}
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
	if cmd.Process != nil {
		go func() { _ = cmd.Wait() }()
	}
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
