package main

/* ------------------- automatic Twitch clips + viewer count ------------------
 *
 * Clips: a highlight the camera was on (multikill, dynamite, objective ...)
 * with at least min_score becomes a Twitch clip. The clip is made a few
 * seconds after the highlight (so the stream delay has passed); a triple kill
 * that follows a double kill only upgrades the pending clip's label. After
 * Twitch has processed it (~15 s) the clip is checked and optionally posted
 * to the Twitch chat. Needs the token scope clips:edit (Connect with Twitch
 * again after updating). Settings and the last 100 clips: clips.json.
 *
 * Viewers: every 60 s the stream's live state and viewer count (Helix
 * streams), for /twitch/status and the panel's statistics.
 */

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type ClipSettings struct {
	Enabled        bool `json:"enabled"`
	MinScore       int  `json:"min_score"`        // 6 = double kill, 8 = dynamite, 9 = triple kill
	MinIntervalSec int  `json:"min_interval_sec"` // at most one clip per ...
	ToChat         bool `json:"to_chat"`          // post the clip link in the Twitch chat
}

type ClipRec struct {
	ID      string `json:"id"`
	URL     string `json:"url,omitempty"`
	EditURL string `json:"edit_url,omitempty"`
	Label   string `json:"label"`
	Player  string `json:"player,omitempty"`
	Map     string `json:"map,omitempty"`
	Server  string `json:"server,omitempty"`
	Score   int    `json:"score"`
	At      int64  `json:"at"`
	Status  string `json:"status"` // pending | ok | failed
	Error   string `json:"error,omitempty"`
}

const (
	clipDelay   = 8 * time.Second  // highlight -> clip (stream delay)
	clipCheck   = 15 * time.Second // clip -> processed?
	clipKeep    = 100
	clipsScope  = "clips:edit"
	defaultClip = 9
)

func defaultClipSettings() ClipSettings {
	return ClipSettings{Enabled: false, MinScore: defaultClip, MinIntervalSec: 120, ToChat: true}
}

func clampClipSettings(s ClipSettings) ClipSettings {
	s.MinScore = clampInt(s.MinScore, 5, 30)
	s.MinIntervalSec = clampInt(s.MinIntervalSec, 30, 3600)
	return s
}

var clips struct {
	sync.Mutex
	Settings ClipSettings `json:"settings"`
	Clips    []ClipRec    `json:"clips"`
	pending  *Highlight
	lastAt   time.Time
	lastErr  string
}

func clipsFile() string { return filepath.Join(filepath.Dir(configPath), "clips.json") }

func loadClips() {
	clips.Lock()
	defer clips.Unlock()
	clips.Settings = defaultClipSettings()
	if b, err := os.ReadFile(clipsFile()); err == nil {
		var v struct {
			Settings *ClipSettings `json:"settings"`
			Clips    []ClipRec     `json:"clips"`
		}
		if json.Unmarshal(b, &v) == nil {
			if v.Settings != nil {
				clips.Settings = *v.Settings
			}
			clips.Clips = v.Clips
		}
	}
	clips.Settings = clampClipSettings(clips.Settings)
}

func saveClipsLocked() {
	b, _ := json.MarshalIndent(map[string]any{"settings": clips.Settings, "clips": clips.Clips}, "", "  ")
	tmp := clipsFile() + ".tmp"
	if os.WriteFile(tmp, append(b, '\n'), 0644) == nil {
		_ = os.Rename(tmp, clipsFile())
	}
}

// clipWanted decides whether a highlight should become a clip. Pure (tested).
func clipWanted(s ClipSettings, h Highlight, last, now time.Time, replayOnAir bool) bool {
	return s.Enabled && h.Replayable && h.Score >= s.MinScore && !replayOnAir &&
		(last.IsZero() || now.Sub(last) >= time.Duration(s.MinIntervalSec)*time.Second)
}

// twitchClipHighlight is called for every highlight (from the event feed).
func twitchClipHighlight(h Highlight) {
	if twitch == nil {
		return
	}
	clips.Lock()
	defer clips.Unlock()
	if p := clips.pending; p != nil {
		// a bigger moment of the same play (double -> triple): better label
		if strings.EqualFold(p.Player, h.Player) && h.Score > p.Score {
			*p = h
		}
		return
	}
	if !clipWanted(clips.Settings, h, clips.lastAt, time.Now(), replay.onAir()) {
		return
	}
	hc := h
	clips.pending = &hc
	clips.lastAt = time.Now()
	goGuarded("twitch-clip", func() {
		time.Sleep(clipDelay)
		clips.Lock()
		h := *clips.pending
		clips.pending = nil
		clips.Unlock()
		makeClip(h)
	})
}

// makeClip creates the clip, records it, checks it and posts it.
func makeClip(h Highlight) {
	rec := ClipRec{Label: highlightLabel(h), Player: h.Player, Map: h.Map, Server: h.Server, Score: h.Score,
		At: time.Now().Unix(), Status: "pending"}
	if live, _ := twitch.viewerInfo(); !live {
		return // not live on Twitch: nothing to clip
	}
	id, edit, err := twitch.createClip()
	if err != nil {
		clips.Lock()
		clips.lastErr = err.Error()
		clips.Unlock()
		log.Println("twitch: clip failed:", err)
		return
	}
	rec.ID, rec.EditURL, rec.URL = id, edit, "https://clips.twitch.tv/"+id
	clips.Lock()
	clips.lastErr = ""
	clips.Clips = append(clips.Clips, rec)
	if len(clips.Clips) > clipKeep {
		clips.Clips = clips.Clips[len(clips.Clips)-clipKeep:]
	}
	saveClipsLocked()
	clips.Unlock()
	log.Printf("twitch: clip %s -- %s", id, rec.Label)

	time.Sleep(clipCheck)
	ok, err := twitch.clipExists(id)
	status, msg := "ok", ""
	if err != nil || !ok {
		status, msg = "failed", "Twitch did not publish the clip (stream too short or not live?)"
		if err != nil {
			msg = err.Error()
		}
	}
	clips.Lock()
	for i := range clips.Clips {
		if clips.Clips[i].ID == id {
			clips.Clips[i].Status, clips.Clips[i].Error = status, msg
		}
	}
	toChat := clips.Settings.ToChat
	saveClipsLocked()
	clips.Unlock()
	if status == "ok" && toChat {
		chatTwitchPost(fmt.Sprintf("🎬 %s (%s) %s", rec.Label, rec.Map, rec.URL))
	}
}

/* ------------------------------ Helix calls ------------------------------- */

type viewerState struct {
	sync.Mutex
	live    bool
	viewers int
	started string
	at      time.Time
	err     string
}

var viewers viewerState

// viewerInfo: live + viewer count, at most 60 s old.
func (t *twitchClient) viewerInfo() (bool, int) {
	viewers.Lock()
	fresh := time.Since(viewers.at) < 60*time.Second
	live, n := viewers.live, viewers.viewers
	viewers.Unlock()
	if fresh {
		return live, n
	}
	t.pollViewers()
	viewers.Lock()
	defer viewers.Unlock()
	return viewers.live, viewers.viewers
}

func (t *twitchClient) pollViewers() {
	ht, ok := t.tr.(*httpTransport)
	if !ok {
		return
	}
	var live bool
	var n int
	var started string
	t.mu.Lock()
	err := t.doHelixLocked(func(tok, bid string) error {
		req, err := helixReq("GET", "https://api.twitch.tv/helix/streams?user_id="+bid, t.clientID, tok, nil)
		if err != nil {
			return err
		}
		resp, err := ht.hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == 401 {
			return errTwitchUnauthorized
		}
		if resp.StatusCode != 200 {
			return errStr("twitch streams: status " + resp.Status)
		}
		var r struct {
			Data []struct {
				Type        string `json:"type"`
				ViewerCount int    `json:"viewer_count"`
				StartedAt   string `json:"started_at"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			return err
		}
		if len(r.Data) > 0 && r.Data[0].Type == "live" {
			live, n, started = true, r.Data[0].ViewerCount, r.Data[0].StartedAt
		}
		return nil
	})
	t.mu.Unlock()
	viewers.Lock()
	viewers.at = time.Now()
	if err != nil {
		viewers.err = err.Error()
	} else {
		viewers.live, viewers.viewers, viewers.started, viewers.err = live, n, started, ""
	}
	viewers.Unlock()
}

// viewerLoop keeps the viewer count fresh for /twitch/status.
func viewerLoop() {
	for {
		if twitch != nil {
			twitch.pollViewers()
		}
		time.Sleep(60 * time.Second)
	}
}

func viewerStatus() map[string]any {
	viewers.Lock()
	defer viewers.Unlock()
	m := map[string]any{"live": viewers.live, "viewers": viewers.viewers}
	if viewers.started != "" && viewers.live {
		m["live_since"] = viewers.started
	}
	if !viewers.at.IsZero() {
		m["viewers_age_sec"] = int(time.Since(viewers.at).Seconds())
	}
	if viewers.err != "" {
		m["viewers_error"] = viewers.err
	}
	return m
}

func (t *twitchClient) createClip() (id, editURL string, err error) {
	ht, ok := t.tr.(*httpTransport)
	if !ok {
		return "", "", errStr("no Twitch transport")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	err = t.doHelixLocked(func(tok, bid string) error {
		req, err := helixReq("POST", "https://api.twitch.tv/helix/clips?broadcaster_id="+bid, t.clientID, tok, nil)
		if err != nil {
			return err
		}
		resp, err := ht.hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case 401:
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			if strings.Contains(string(b), "scope") || strings.Contains(string(b), "Missing") {
				return errStr("the Twitch token may not make clips -- System -> Connect with Twitch again (scope clips:edit)")
			}
			return errTwitchUnauthorized
		case 403:
			return errStr("Twitch refused the clip (403): clips switched off for the channel, or the token lacks clips:edit -- connect again")
		case 404:
			return errStr("not live on Twitch")
		case 200, 202:
		default:
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return errStr("twitch clip: status " + resp.Status + " " + string(b))
		}
		var r struct {
			Data []struct {
				ID      string `json:"id"`
				EditURL string `json:"edit_url"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || len(r.Data) == 0 {
			return errStr("twitch clip: empty answer")
		}
		id, editURL = r.Data[0].ID, r.Data[0].EditURL
		return nil
	})
	return id, editURL, err
}

func (t *twitchClient) clipExists(id string) (bool, error) {
	ht, ok := t.tr.(*httpTransport)
	if !ok {
		return false, errStr("no Twitch transport")
	}
	found := false
	t.mu.Lock()
	defer t.mu.Unlock()
	err := t.doHelixLocked(func(tok, bid string) error {
		req, err := helixReq("GET", "https://api.twitch.tv/helix/clips?id="+id, t.clientID, tok, nil)
		if err != nil {
			return err
		}
		resp, err := ht.hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == 401 {
			return errTwitchUnauthorized
		}
		if resp.StatusCode != 200 {
			return errStr("twitch clips: status " + resp.Status)
		}
		var r struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			return err
		}
		found = len(r.Data) > 0
		return nil
	})
	return found, err
}

/* ---------------------------------- HTTP ---------------------------------- */

// GET  /twitch/clips -> {"settings", "clips" (newest first), "twitch", "scope_ok", "last_error"}
// POST /twitch/clips -> partial ClipSettings
func handleTwitchClips(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method == http.MethodPost {
		body, err := readLimited(r, 4096)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		clips.Lock()
		next := clips.Settings
		if err := json.Unmarshal(body, &next); err != nil {
			clips.Unlock()
			writeJSON(w, 400, map[string]string{"error": "invalid JSON: " + err.Error()})
			return
		}
		clips.Settings = clampClipSettings(next)
		saveClipsLocked()
		s := clips.Settings
		clips.Unlock()
		log.Printf("twitch: clip settings via panel: enabled %v, min score %d, every %ds, to chat %v", s.Enabled, s.MinScore, s.MinIntervalSec, s.ToChat)
	} else if r.Method != http.MethodGet {
		writeJSON(w, 405, map[string]string{"error": "GET or POST"})
		return
	}
	clips.Lock()
	list := make([]ClipRec, 0, len(clips.Clips))
	for i := len(clips.Clips) - 1; i >= 0; i-- {
		list = append(list, clips.Clips[i])
	}
	m := map[string]any{"settings": clips.Settings, "clips": list, "twitch": twitch != nil}
	if clips.lastErr != "" {
		m["last_error"] = clips.lastErr
	}
	clips.Unlock()
	if a := twitchAuthInfo(); a != nil {
		if sc, ok := a["scopes"].([]string); ok {
			has := false
			for _, s := range sc {
				has = has || s == clipsScope
			}
			m["scope_ok"] = has
		}
	}
	writeJSON(w, 200, m)
}
