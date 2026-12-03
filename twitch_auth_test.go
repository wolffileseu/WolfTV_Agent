package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTwitchConnectFlow(t *testing.T) {
	oldPath, oldCfg, oldTw := configPath, cfg, twitch
	oldTokEP, oldValEP := twitchTokenEndpoint, twitchValidateEndpoint
	configPath = filepath.Join(t.TempDir(), "config.json")
	cfg.Token = "test-token-1234567890"
	cfg.TwitchClientID, cfg.TwitchClientSecret, cfg.TwitchRefreshToken = "cid_from_config", "sec_from_config", "rt_old"
	fake := &fakeTransport{}
	twitch = &twitchClient{tr: fake, clientID: "cid_from_config", secret: "sec_from_config", refreshToken: "rt_old", disabled: true}
	var gotForm url.Values
	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.PostForm
		if r.PostForm.Get("code") != "good" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"status":400,"message":"Invalid authorization code"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"at_new","refresh_token":"rt_new","expires_in":14000}`))
	}))
	valSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"login":"wolffiles","scopes":["channel:manage:broadcast","chat:edit","chat:read"]}`))
	}))
	twitchTokenEndpoint, twitchValidateEndpoint = tokSrv.URL, valSrv.URL
	t.Cleanup(func() {
		tokSrv.Close()
		valSrv.Close()
		time.Sleep(50 * time.Millisecond) // let twitch.init finish
		twitch.mu.Lock()
		twitch.mu.Unlock()
		configPath, cfg, twitch = oldPath, oldCfg, oldTw
		twitchTokenEndpoint, twitchValidateEndpoint = oldTokEP, oldValEP
	})

	call := func(h http.HandlerFunc, method, target string, body any) (int, map[string]any) {
		var rd *strings.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		} else {
			rd = strings.NewReader("")
		}
		req := httptest.NewRequest(method, target, rd)
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		rec := httptest.NewRecorder()
		h(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}

	code, m := call(handleTwitchAuthURL, "GET", "/twitch/auth/url?redirect_uri="+url.QueryEscape("https://panel.example/twitch-connect.php"), nil)
	if code != 200 {
		t.Fatalf("auth url: %d %v", code, m)
	}
	u, _ := url.Parse(m["url"].(string))
	q := u.Query()
	if q.Get("client_id") != "cid_from_config" || q.Get("scope") != twitchScopes || q.Get("state") == "" {
		t.Fatalf("authorize url: %s", u)
	}
	state := q.Get("state")

	// a wrong code is reported with a hint, and burns the state
	if code, m = call(handleTwitchAuth, "POST", "/twitch/auth", map[string]string{"code": "bad", "state": state,
		"redirect_uri": "https://panel.example/twitch-connect.php"}); code != 502 || !strings.Contains(m["error"].(string), "connect again") {
		t.Fatalf("bad code: %d %v", code, m)
	}
	if code, _ = call(handleTwitchAuth, "POST", "/twitch/auth", map[string]string{"code": "good", "state": state}); code != 400 {
		t.Fatalf("reused state accepted: %d", code)
	}

	_, m = call(handleTwitchAuthURL, "GET", "/twitch/auth/url?redirect_uri="+url.QueryEscape("https://panel.example/twitch-connect.php"), nil)
	u, _ = url.Parse(m["url"].(string))
	code, m = call(handleTwitchAuth, "POST", "/twitch/auth", map[string]string{"code": "good", "state": u.Query().Get("state"),
		"redirect_uri": "https://panel.example/twitch-connect.php"})
	if code != 200 || m["login"] != "wolffiles" {
		t.Fatalf("connect: %d %v", code, m)
	}
	if gotForm.Get("client_secret") != "sec_from_config" || gotForm.Get("redirect_uri") != "https://panel.example/twitch-connect.php" {
		t.Fatalf("token request: %v", gotForm)
	}
	twitch.mu.Lock()
	rt, dis := twitch.refreshToken, twitch.disabled
	twitch.mu.Unlock()
	if rt != "rt_new" || dis {
		t.Fatalf("live client not updated: %q disabled=%v", rt, dis)
	}
	st, err := os.Stat(twitchAuthPath())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatalf("twitch-auth.json mode %v", st.Mode().Perm())
	}
	if id, sec, ref, fromFile := twitchCreds(); id != "cid_from_config" || sec != "sec_from_config" || ref != "rt_new" || !fromFile {
		t.Fatalf("creds: %s %s %s %v", id, sec, ref, fromFile)
	}

	// a new app (client id) drops the old app's token
	if code, m = call(handleTwitchAuthApp, "POST", "/twitch/auth/app", map[string]string{"client_id": "cid_second_app_1", "client_secret": "secret_second_1"}); code != 200 {
		t.Fatalf("app: %d %v", code, m)
	}
	if id, _, ref, _ := twitchCreds(); id != "cid_second_app_1" || ref != "" {
		t.Fatalf("after app change: %s %q", id, ref)
	}
	if code, _ = call(handleTwitchAuthApp, "POST", "/twitch/auth/app", map[string]string{"client_id": "x", "client_secret": "y"}); code != 400 {
		t.Fatalf("bad app accepted: %d", code)
	}
}
