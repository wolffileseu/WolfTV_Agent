package main

/* ------------------ stream target (where the stream goes) ------------------
 *
 * The panel sets where the stream goes -- Twitch, YouTube, Kick or any RTMP(S)
 * server -- and the stream key, without editing config.json. It is stored in
 * stream-target.json next to config.json (mode 0600, the key never leaves the
 * agent again: GET answers key_set, logs and /status show the URL masked).
 *
 *   without OBS   it replaces stream_url; a running ffmpeg restarts on the
 *                 new target (a few seconds gap), an idle one starts there.
 *   with OBS      it is written into OBS (Settings -> Stream, custom server);
 *                 OBS uses it from its next stream start.
 *
 * Removing it (clear) falls back to config.json's stream_url.
 */

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/andreykaipov/goobs/api/requests/config"
	"github.com/andreykaipov/goobs/api/typedefs"
)

// StreamTarget is stream-target.json.
type StreamTarget struct {
	Service string `json:"service"`          // twitch | youtube | kick | custom
	Server  string `json:"server,omitempty"` // RTMP(S) server ("" = the service's default)
	Key     string `json:"key,omitempty"`    // stream key ("" with custom = the server URL is complete)
}

type streamService struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Server string `json:"server"`
	Hint   string `json:"hint"`
}

// streamServices: known services. Kick has a server per channel (shown in
// the Kick dashboard next to the key), so it has no default.
var streamServices = []streamService{
	{"twitch", "Twitch", "rtmp://live.twitch.tv/app", "key: twitch.tv/dashboard -> Settings -> Stream"},
	{"youtube", "YouTube", "rtmp://a.rtmp.youtube.com/live2", "key: YouTube Studio -> Go live -> Stream"},
	{"kick", "Kick", "", "server URL and key: kick.com dashboard -> Settings -> Stream URL & Key"},
	{"custom", "Other RTMP(S) server", "", "full URL, or server + key"},
}

func streamServiceByID(id string) *streamService {
	for i := range streamServices {
		if streamServices[i].ID == id {
			return &streamServices[i]
		}
	}
	return nil
}

var stgt struct {
	sync.Mutex
	cur *StreamTarget // nil = none set in the panel
}

func streamTargetFile() string { return filepath.Join(filepath.Dir(configPath), "stream-target.json") }

// validStreamTarget normalises t. Pure (tested).
func validStreamTarget(t *StreamTarget) error {
	t.Service = strings.ToLower(strings.TrimSpace(t.Service))
	t.Server = strings.TrimSpace(t.Server)
	t.Key = strings.TrimSpace(t.Key)
	svc := streamServiceByID(t.Service)
	if svc == nil {
		return fmt.Errorf("service: twitch, youtube, kick or custom")
	}
	if t.Server == "" {
		t.Server = svc.Server
	}
	if t.Server == "" {
		return fmt.Errorf("%s needs the server URL (rtmp:// or rtmps://)", svc.Label)
	}
	u, err := url.Parse(t.Server)
	if err != nil || (u.Scheme != "rtmp" && u.Scheme != "rtmps") || u.Host == "" {
		return fmt.Errorf("server: an rtmp:// or rtmps:// URL")
	}
	if strings.ContainsAny(t.Server, " \t\r\n\"'") {
		return fmt.Errorf("server: no spaces or quotes")
	}
	if strings.Contains(t.Server, "****") {
		return fmt.Errorf("server: the key is hidden (****) -- enter the full URL with the key again")
	}
	if strings.ContainsAny(t.Key, " \t\r\n\"'/") || len(t.Key) > 256 {
		return fmt.Errorf("key: one word, no spaces, quotes or slashes")
	}
	if t.Key == "" && t.Service != "custom" {
		return fmt.Errorf("the stream key is missing")
	}
	if t.Key == "" && strings.Trim(u.Path, "/") == "" {
		return fmt.Errorf("server: without a key the URL must be complete (rtmp://host/app/key)")
	}
	return nil
}

// targetURL is the full push URL (what ffmpeg gets). Pure (tested).
func targetURL(t StreamTarget) string {
	if t.Key == "" {
		return t.Server
	}
	return strings.TrimRight(t.Server, "/") + "/" + t.Key
}

// splitStreamURL turns a full URL into OBS's server + key (last path part).
func splitStreamURL(u string) (server, key string) {
	if i := strings.LastIndexByte(u, '/'); i > len("rtmps://") {
		return u[:i], u[i+1:]
	}
	return u, ""
}

// readConfigFile parses config.json as it is on disk (no panel overrides).
func readConfigFile() (Config, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return Config{}, err
	}
	return parseConfigBytes(data, false)
}

func loadStreamTarget() {
	var t *StreamTarget
	if b, err := os.ReadFile(streamTargetFile()); err == nil {
		var v StreamTarget
		if json.Unmarshal(b, &v) == nil && validStreamTarget(&v) == nil {
			t = &v
		} else {
			log.Printf("stream: %s is invalid -- using config.json's stream_url", streamTargetFile())
		}
	}
	stgt.Lock()
	stgt.cur = t
	stgt.Unlock()
}

// applyStreamTarget puts the panel's target over config.json's stream_url.
func applyStreamTarget(c *Config) {
	stgt.Lock()
	t := stgt.cur
	stgt.Unlock()
	if t != nil {
		c.StreamURL = targetURL(*t)
	}
}

func streamTargetView() map[string]any {
	stgt.Lock()
	t := stgt.cur
	stgt.Unlock()
	m := map[string]any{"mode": streamMode(), "services": streamServices}
	cfgMu.Lock()
	u := cfg.StreamURL
	cfgMu.Unlock()
	switch {
	case t != nil:
		m["source"] = "panel"
		m["service"] = t.Service
		m["server"] = serverForPanel(*t)
		m["key_set"] = t.Key != ""
		m["target"] = maskStreamURL(targetURL(*t))
	case u != "":
		m["source"] = "config.json"
		m["target"] = maskStreamURL(u)
	default:
		m["source"] = "none"
	}
	return m
}

// serverForPanel is the server URL as GET /stream/target shows it: a full
// URL that carries the key itself (custom without a separate key) or a
// user:password part is masked; a plain ingest server is shown as it is. The
// panel sends the shown value back unchanged on save, which keeps the stored
// one (updateStreamTarget).
func serverForPanel(t StreamTarget) string {
	u, err := url.Parse(t.Server)
	if t.Key == "" || err != nil || u.User != nil {
		return maskStreamURL(t.Server)
	}
	return t.Server
}

// updateStreamTarget stores (or with clear removes) the target and applies it.
func updateStreamTarget(body []byte) (notes []string, err error) {
	var in struct {
		StreamTarget
		Clear bool `json:"clear"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("invalid JSON: %v", err)
	}
	stgt.Lock()
	prev := stgt.cur
	stgt.Unlock()
	var next *StreamTarget
	if !in.Clear {
		t := in.StreamTarget
		// an empty key keeps the stored one (the panel never sees it)
		if strings.TrimSpace(t.Key) == "" && prev != nil && strings.EqualFold(strings.TrimSpace(t.Service), prev.Service) &&
			(strings.TrimSpace(t.Server) == "" || strings.TrimSpace(t.Server) == prev.Server ||
				strings.TrimSpace(t.Server) == serverForPanel(*prev)) {
			t.Key, t.Server = prev.Key, prev.Server
		}
		if err := validStreamTarget(&t); err != nil {
			return nil, err
		}
		next = &t
	}
	if next != nil {
		b, _ := json.MarshalIndent(next, "", "  ")
		tmp := streamTargetFile() + ".tmp"
		if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
			return nil, fmt.Errorf("could not save %s: %v", streamTargetFile(), err)
		}
		_ = os.Chmod(tmp, 0600)
		if err := os.Rename(tmp, streamTargetFile()); err != nil {
			return nil, fmt.Errorf("could not save %s: %v", streamTargetFile(), err)
		}
	} else if err := os.Remove(streamTargetFile()); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	stgt.Lock()
	stgt.cur = next
	stgt.Unlock()

	// config.json's own stream_url is the fallback after a clear
	base := ""
	if c, err := readConfigFile(); err == nil {
		base = c.StreamURL
	}
	cfgMu.Lock()
	old := cfg.StreamURL
	if next != nil {
		cfg.StreamURL = targetURL(*next)
	} else {
		cfg.StreamURL = base
	}
	now := cfg.StreamURL
	cfgMu.Unlock()

	if next != nil {
		svc := streamServiceByID(next.Service)
		log.Printf("stream: target set in the panel: %s %s", svc.Label, maskStreamURL(now))
	} else {
		log.Printf("stream: panel target removed -- config.json's stream_url (%s)", maskStreamURL(now))
	}
	if obsOn() {
		return append(notes, applyOBSTarget(now)), nil
	}
	return append(notes, applyFFmpegTarget(old, now)...), nil
}

// applyFFmpegTarget makes the agent's own ffmpeg stream go to the new URL.
func applyFFmpegTarget(old, now string) []string {
	switch {
	case now == "":
		ffmpegStreamStop()
		return []string{"no stream target any more -- ffmpeg stopped, ET keeps running"}
	case old == now:
		return []string{"target unchanged"}
	}
	if !ensureFFmpegLoops() {
		return []string{"saved -- this system cannot stream with ffmpeg (Linux or Windows only)"}
	}
	if ffmpegRestart() {
		return []string{"stream restarted to the new target (a few seconds gap)"}
	}
	st.mu.Lock()
	desired := st.desired
	st.mu.Unlock()
	if desired {
		ffmpegStreamStart()
		return []string{"stream starting to the new target"}
	}
	return []string{"saved -- the stream goes there when the broadcast starts"}
}

// applyOBSTarget writes the target into OBS's stream settings.
func applyOBSTarget(u string) string {
	if u == "" {
		return "removed -- OBS keeps the stream settings it has"
	}
	c, err := obsClient()
	if err != nil {
		return "saved, but OBS was not reachable: " + err.Error() + " -- apply it again when OBS runs"
	}
	defer c.Disconnect()
	server, key := splitStreamURL(u)
	_, err = c.Config.SetStreamServiceSettings(config.NewSetStreamServiceSettingsParams().
		WithStreamServiceType("rtmp_custom").
		WithStreamServiceSettings(&typedefs.StreamServiceSettings{Server: server, Key: key}))
	if err != nil {
		return "OBS refused the stream settings: " + err.Error()
	}
	_, streaming, _ := cachedOBSStatus()
	if streaming {
		return "written into OBS -- used from the next stream start (Stop + Start the broadcast to switch now)"
	}
	return "written into OBS (Settings -> Stream)"
}

// GET  /stream/target -> service, server, key_set, masked target, services
// POST /stream/target -> {"service","server","key"} or {"clear":true}
func handleStreamTarget(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, streamTargetView())
	case http.MethodPost:
		body, err := readLimited(r, 8*1024)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		notes, err := updateStreamTarget(body)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		v := streamTargetView()
		v["notes"] = notes
		writeJSON(w, 200, v)
	default:
		writeJSON(w, 405, map[string]string{"error": "GET or POST"})
	}
}
