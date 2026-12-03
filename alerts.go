package main

// Alerts to a Discord webhook, event counters and the daily summary.
//
// Two kinds of alerts:
//   - events, raised where they happen: crash, hung ET, liveness exit, ET
//     relaunched by the watchdog, agent started, update available/installed;
//   - states, watched by healthAlertLoop: stream not live, OBS unreachable,
//     ET/pipeline down, no audio. A state alerts only after it has lasted
//     alert_grace_sec (a server switch must not page anyone), and sends a
//     single "recovered" message when it clears.
//
// Nothing here can block the agent: alerts go through a bounded queue to one
// sender goroutine with a 10 s HTTP timeout; a full queue drops the alert
// (counted). The same alert kind is sent at most once per alert_cooldown_sec.
// Every event is counted for the daily summary whether or not a webhook is set.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

/* -------------------------------- counters -------------------------------- */

// eventStats counts events since the last daily summary.
type eventStats struct {
	mu     sync.Mutex
	since  time.Time
	counts map[string]int
}

var stats = &eventStats{since: time.Now(), counts: map[string]int{}}

func (s *eventStats) add(kind string) {
	s.mu.Lock()
	s.counts[kind]++
	s.mu.Unlock()
}

// take returns the counts and the period start, and starts a new period.
func (s *eventStats) take(now time.Time) (map[string]int, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, since := s.counts, s.since
	s.counts, s.since = map[string]int{}, now
	return c, since
}

func (s *eventStats) snapshot() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := make(map[string]int, len(s.counts))
	for k, v := range s.counts {
		c[k] = v
	}
	return c
}

/* --------------------------------- sender --------------------------------- */

type alertMsg struct {
	kind, url, content string        // url + content fixed at enqueue time (no cfg reads in the sender)
	done               chan struct{} // closed after the post (sync alerts), may be nil
}

type alerter struct {
	ch      chan alertMsg
	mu      sync.Mutex
	last    map[string]time.Time
	client  *http.Client
	sent    int
	dropped int
	failed  int
	now     func() time.Time
}

var alerts = newAlerter()

func newAlerter() *alerter {
	a := &alerter{
		ch:     make(chan alertMsg, 64),
		last:   map[string]time.Time{},
		client: &http.Client{Timeout: 10 * time.Second},
		now:    time.Now,
	}
	go a.run() // plain go: the sender must not depend on the crash machinery it reports on
	return a
}

// alertEvent counts an event and, if a webhook is configured and the kind is
// not cooling down, queues an alert. Never blocks.
func alertEvent(kind, text string) {
	stats.add(kind)
	alerts.enqueue(kind, text, nil)
}

// alertNow is alertEvent for exit paths: it waits up to d for the post.
func alertNow(kind, text string, d time.Duration) {
	stats.add(kind)
	done := make(chan struct{})
	if !alerts.enqueue(kind, text, done) {
		return
	}
	select {
	case <-done:
	case <-time.After(d):
	}
}

func (a *alerter) enqueue(kind, text string, done chan struct{}) bool {
	url := cfg.AlertWebhookURL
	if url == "" {
		return false
	}
	a.mu.Lock()
	now := a.now()
	cool := time.Duration(cfg.AlertCooldownSec) * time.Second
	if t, ok := a.last[kind]; ok && now.Sub(t) < cool {
		a.mu.Unlock()
		return false
	}
	a.last[kind] = now
	a.mu.Unlock()
	select {
	case a.ch <- alertMsg{kind, url, formatAlert(kind, text), done}:
		return true
	default:
		a.mu.Lock()
		a.dropped++
		a.mu.Unlock()
		return false
	}
}

func (a *alerter) run() {
	for m := range a.ch {
		err := a.post(m.url, m.content)
		a.mu.Lock()
		if err != nil {
			a.failed++
		} else {
			a.sent++
		}
		a.mu.Unlock()
		if err != nil {
			log.Printf("alert: %s not delivered: %v", m.kind, err)
		}
		if m.done != nil {
			close(m.done)
		}
	}
}

func (a *alerter) post(url, content string) error {
	if url == "" {
		return nil
	}
	if r := []rune(content); len(r) > 1900 { // Discord limit is 2000
		content = string(r[:1900]) + " …"
	}
	body, _ := json.Marshal(map[string]any{
		"username":         "WolfTV Agent",
		"content":          content,
		"allowed_mentions": map[string]any{"parse": []string{}}, // never ping @everyone from log text
	})
	resp, err := a.client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook answered HTTP %d", resp.StatusCode)
	}
	return nil
}

func (a *alerter) counters() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return map[string]int{"sent": a.sent, "failed": a.failed, "dropped": a.dropped}
}

// alertIcons gives each kind a symbol so the channel reads at a glance.
var alertIcons = map[string]string{
	"start": "🟢", "crash": "💥", "liveness": "🧊", "hang": "🧊", "et-relaunch": "🔄",
	"stream-down": "🔴", "obs-down": "🔴", "et-down": "🔴", "audio-silent": "🔇",
	"stream-up": "✅", "obs-up": "✅", "et-up": "✅", "audio-back": "🔊",
	"update-available": "📦", "update-installed": "⬆️", "update-failed": "⚠️",
	"daily": "📊", "test": "🔔",
}

func alertName() string {
	if cfg.AlertName != "" {
		return cfg.AlertName
	}
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return "wolftv-agent"
}

func formatAlert(kind, text string) string {
	icon := alertIcons[kind]
	if icon == "" {
		icon = "ℹ️"
	}
	return fmt.Sprintf("%s **%s** — %s", icon, alertName(), text)
}

/* ------------------------------ state alerts ------------------------------ */

// condition tracks one watched state: bad must persist for grace before it
// fires once; when it clears after having fired, it recovers once.
type condition struct {
	badSince time.Time
	alerted  bool
}

func (c *condition) step(bad bool, now time.Time, grace time.Duration) (fire, recovered bool) {
	if !bad {
		recovered = c.alerted
		c.badSince, c.alerted = time.Time{}, false
		return false, recovered
	}
	if c.badSince.IsZero() {
		c.badSince = now
	}
	if !c.alerted && now.Sub(c.badSince) >= grace {
		c.alerted = true
		return true, false
	}
	return false, false
}

// reset forgets the state without a recovery message (broadcast stopped).
func (c *condition) reset() { c.badSince, c.alerted = time.Time{}, false }

// healthInput is what the state checks look at (gathered without blocking).
type healthInput struct {
	ok                         bool // false: st.mu busy, skip this round
	desired, etRunning, pipeUp bool
	obsUp, streaming           bool
	obsOff                     bool // obs_enabled false: no OBS alerts
	ffmpeg                     bool // the agent streams with ffmpeg (streaming = ffmpeg runs)
	audioWatched, audioSilent  bool
	server                     string
}

type healthWatch struct {
	et, obs, stream, audio condition
}

type healthAlert struct{ kind, text string }

// step evaluates all states once (pure; tested).
func (h *healthWatch) step(in healthInput, now time.Time, grace time.Duration) []healthAlert {
	var out []healthAlert
	if !in.ok {
		return nil
	}
	if !in.desired { // broadcast deliberately off: nothing to watch
		h.et.reset()
		h.obs.reset()
		h.stream.reset()
		h.audio.reset()
		return nil
	}
	where := ""
	if in.server != "" {
		where = " (" + in.server + ")"
	}
	check := func(c *condition, bad bool, downKind, downText, upKind, upText string) {
		fire, rec := c.step(bad, now, grace)
		if fire {
			out = append(out, healthAlert{downKind, fmt.Sprintf(downText, grace.Round(time.Second))})
		}
		if rec {
			out = append(out, healthAlert{upKind, upText})
		}
	}
	check(&h.et, !in.etRunning || !in.pipeUp, "et-down",
		"ET / pipeline down for %v"+where+" — the watchdog keeps trying", "et-up", "ET pipeline is back"+where)
	check(&h.obs, !in.obsOff && !in.obsUp, "obs-down", "OBS not reachable for %v", "obs-up", "OBS is reachable again")
	if in.ffmpeg {
		check(&h.stream, !in.streaming, "stream-down",
			"stream is NOT live for %v (ffmpeg not running -- see the agent log)", "stream-up", "stream is live again")
	} else {
		check(&h.stream, !in.obsOff && in.obsUp && !in.streaming, "stream-down",
			"stream is NOT live for %v (OBS up, not streaming)", "stream-up", "stream is live again")
	}
	check(&h.audio, in.audioWatched && in.streaming && in.audioSilent, "audio-silent",
		"no audio on the stream for %v", "audio-back", "stream audio is back")
	return out
}

func gatherHealth() healthInput {
	var in healthInput
	if !lockWithin(&st.mu, statusLockWait) {
		return in
	}
	in.ok = true
	in.desired = st.desired
	in.etRunning = st.etCmd != nil || st.adopted
	in.pipeUp = st.pipeUp
	in.server = st.currentServer
	if (cfg.AudioInput != "" || ffmpegStreamOn()) && st.audioMonUp && !st.audioLastLoud.IsZero() {
		in.audioWatched = true
		in.audioSilent = time.Since(st.audioLastLoud) >= time.Duration(cfg.AudioSilenceSec)*time.Second
	}
	st.mu.Unlock()
	in.obsUp, in.streaming, _ = cachedOBSStatus()
	in.obsOff = !obsOn()
	if ffmpegStreamOn() {
		in.ffmpeg, in.streaming = true, ffmpegStreaming()
	}
	return in
}

// healthAlertLoop watches the broadcast states every 5 s.
func healthAlertLoop() {
	var h healthWatch
	for {
		time.Sleep(5 * time.Second)
		hb.beat("alerts")
		for _, a := range h.step(gatherHealth(), time.Now(), time.Duration(cfg.AlertGraceSec)*time.Second) {
			log.Printf("alert: %s -- %s", a.kind, a.text)
			alertEvent(a.kind, a.text)
		}
	}
}

/* ------------------------------ daily summary ----------------------------- */

var agentStarted = time.Now()

// summaryLabels: event kinds shown in the daily summary, in order.
var summaryLabels = []struct{ kind, label string }{
	{"crash", "crashes"}, {"hang", "ET hangs"}, {"et-relaunch", "ET relaunches"},
	{"et-down", "ET outages"}, {"stream-down", "stream outages"}, {"obs-down", "OBS outages"},
	{"audio-silent", "audio outages"}, {"update-installed", "updates installed"},
}

func formatSummary(counts map[string]int, since, now time.Time, uptime time.Duration) string {
	var parts []string
	for _, l := range summaryLabels {
		parts = append(parts, fmt.Sprintf("%s %d", l.label, counts[l.kind]))
	}
	var other []string
	for k, v := range counts {
		known := k == "start" || k == "daily"
		for _, l := range summaryLabels {
			known = known || l.kind == k
		}
		if !known && !strings.HasSuffix(k, "-up") && k != "audio-back" {
			other = append(other, fmt.Sprintf("%s %d", k, v))
		}
	}
	sort.Strings(other)
	s := fmt.Sprintf("daily summary %s–%s: agent uptime %s, %s",
		since.Format("02.01. 15:04"), now.Format("02.01. 15:04"), fmtDuration(uptime), strings.Join(parts, ", "))
	if len(other) > 0 {
		s += ", " + strings.Join(other, ", ")
	}
	return s
}

func fmtDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	days := int(d.Hours()) / 24
	h := int(d.Hours()) % 24
	m := int(d.Minutes()) % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, h, m)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

func nextMidnight(now time.Time) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())
}

// dailySummaryLoop logs (and optionally posts) the summary at local midnight.
func dailySummaryLoop() {
	for {
		now := time.Now()
		time.Sleep(time.Until(nextMidnight(now)) + time.Second)
		now = time.Now()
		counts, since := stats.take(now)
		s := formatSummary(counts, since, now, now.Sub(agentStarted))
		log.Println(s)
		if cfg.AlertDailySummary {
			alerts.enqueue("daily", s, nil)
		}
	}
}

// POST /alerts/test -> post a test message right now (bypasses the cooldown).
func handleAlertTest(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if cfg.AlertWebhookURL == "" {
		writeJSON(w, 400, map[string]string{"error": "alert_webhook_url is not set"})
		return
	}
	if err := alerts.post(cfg.AlertWebhookURL, formatAlert("test", "test alert from agent "+version)); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
