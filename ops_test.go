package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

/* ------------------------------ log rotation ------------------------------ */

func TestRotatingFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "agent.log")
	r, err := openRotating(p, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	line := strings.Repeat("x", 39) + "\n" // 40 bytes
	for i := 0; i < 10; i++ {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{p, p + ".1", p + ".2"} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatalf("%s missing: %v", f, err)
		}
		if fi.Size() > 100 {
			t.Fatalf("%s is %d bytes, over the limit", f, fi.Size())
		}
	}
	if _, err := os.Stat(p + ".3"); err == nil {
		t.Fatal("kept more than log_keep rotated files")
	}
	// total bytes: nothing lost within what is kept (current + .1 + .2 = 3 files of 2 lines)
	cur, _ := os.ReadFile(p)
	if len(cur) != 80 {
		t.Fatalf("current file %d bytes, want 80", len(cur))
	}
}

func TestRotatingFileAppendsExisting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.log")
	os.WriteFile(p, []byte("old line\n"), 0644)
	r, err := openRotating(p, 1<<20, 3)
	if err != nil {
		t.Fatal(err)
	}
	r.Write([]byte("new line\n"))
	r.Close()
	b, _ := os.ReadFile(p)
	if string(b) != "old line\nnew line\n" {
		t.Fatalf("got %q", b)
	}
}

/* -------------------------------- alerts -------------------------------- */

type webhookRecorder struct {
	mu   sync.Mutex
	msgs []map[string]any
	code int
}

func (w *webhookRecorder) handler(rw http.ResponseWriter, r *http.Request) {
	var m map[string]any
	_ = json.NewDecoder(r.Body).Decode(&m)
	w.mu.Lock()
	w.msgs = append(w.msgs, m)
	code := w.code
	w.mu.Unlock()
	if code == 0 {
		code = 204
	}
	rw.WriteHeader(code)
}

func (w *webhookRecorder) contents() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, m := range w.msgs {
		out = append(out, fmt.Sprint(m["content"]))
	}
	return out
}

func withWebhook(t *testing.T) (*webhookRecorder, *alerter) {
	t.Helper()
	rec := &webhookRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	oldURL, oldName, oldCool := cfg.AlertWebhookURL, cfg.AlertName, cfg.AlertCooldownSec
	cfg.AlertWebhookURL, cfg.AlertName, cfg.AlertCooldownSec = srv.URL, "node99", 300
	oldA := alerts
	a := newAlerter()
	alerts = a
	t.Cleanup(func() {
		alerts = oldA
		close(a.ch)
		srv.Close()
		cfg.AlertWebhookURL, cfg.AlertName, cfg.AlertCooldownSec = oldURL, oldName, oldCool
	})
	return rec, a
}

func TestAlertDeliveryAndCooldown(t *testing.T) {
	rec, a := withWebhook(t)
	now := time.Now()
	a.now = func() time.Time { return now }

	alertNow("crash", "boom in director", 3*time.Second)
	alertNow("crash", "boom again", time.Second) // inside cooldown: dropped
	got := rec.contents()
	if len(got) != 1 || !strings.Contains(got[0], "node99") || !strings.Contains(got[0], "boom in director") || !strings.Contains(got[0], "💥") {
		t.Fatalf("delivered %v", got)
	}
	now = now.Add(301 * time.Second)
	alertNow("crash", "later", 3*time.Second)
	if n := len(rec.contents()); n != 2 {
		t.Fatalf("after cooldown: %d messages, want 2", n)
	}
	rec.mu.Lock()
	am, _ := rec.msgs[0]["allowed_mentions"].(map[string]any)
	rec.mu.Unlock()
	if am == nil {
		t.Fatal("allowed_mentions missing: log text could ping @everyone")
	}
	if c := a.counters(); c["sent"] != 2 {
		t.Fatalf("counters %v", c)
	}
}

func TestAlertsOffWithoutWebhook(t *testing.T) {
	old := cfg.AlertWebhookURL
	cfg.AlertWebhookURL = ""
	defer func() { cfg.AlertWebhookURL = old }()
	start := time.Now()
	alertNow("crash", "x", 5*time.Second) // must return at once
	if time.Since(start) > time.Second {
		t.Fatal("alertNow waited without a webhook")
	}
}

// A webhook that never answers must not hold up the caller.
func TestAlertNeverBlocks(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	old := cfg.AlertWebhookURL
	cfg.AlertWebhookURL = srv.URL
	defer func() { cfg.AlertWebhookURL = old }()
	oldA := alerts
	alerts = newAlerter()
	defer func() { alerts = oldA }()

	start := time.Now()
	for i := 0; i < 200; i++ { // fills the queue: extra ones are dropped, not waited for
		alertEvent(fmt.Sprintf("k%d", i), "x")
	}
	alertNow("final", "x", 300*time.Millisecond)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("alerting blocked for %v", d)
	}
}

func TestHealthWatch(t *testing.T) {
	var h healthWatch
	grace := 60 * time.Second
	t0 := time.Now()
	good := healthInput{ok: true, desired: true, etRunning: true, pipeUp: true, obsUp: true, streaming: true, server: "1.2.3.4:27960"}
	kinds := func(as []healthAlert) (k []string) {
		for _, a := range as {
			k = append(k, a.kind)
		}
		return
	}
	if a := h.step(good, t0, grace); len(a) != 0 {
		t.Fatalf("healthy: %v", kinds(a))
	}
	bad := good
	bad.streaming = false
	if a := h.step(bad, t0.Add(10*time.Second), grace); len(a) != 0 {
		t.Fatal("alerted inside the grace period")
	}
	if a := h.step(bad, t0.Add(75*time.Second), grace); len(a) != 1 || a[0].kind != "stream-down" {
		t.Fatalf("after grace: %v", kinds(a))
	}
	if a := h.step(bad, t0.Add(200*time.Second), grace); len(a) != 0 {
		t.Fatal("alerted twice for one outage")
	}
	if a := h.step(good, t0.Add(210*time.Second), grace); len(a) != 1 || a[0].kind != "stream-up" {
		t.Fatalf("recovery: %v", kinds(a))
	}
	// short blip: no alert, no recovery message
	h.step(bad, t0.Add(300*time.Second), grace)
	if a := h.step(good, t0.Add(320*time.Second), grace); len(a) != 0 {
		t.Fatalf("blip produced %v", kinds(a))
	}
	// broadcast stopped on purpose: everything resets silently
	h.step(bad, t0.Add(400*time.Second), grace)
	h.step(bad, t0.Add(500*time.Second), grace)
	off := bad
	off.desired = false
	if a := h.step(off, t0.Add(510*time.Second), grace); len(a) != 0 {
		t.Fatalf("stop produced %v", kinds(a))
	}
	// lock busy: skipped
	if a := h.step(healthInput{}, t0.Add(600*time.Second), grace); a != nil {
		t.Fatal("busy round must be skipped")
	}
	// audio only counts while streaming and watched
	au := good
	au.audioWatched, au.audioSilent = true, true
	h = healthWatch{}
	h.step(au, t0, grace)
	if a := h.step(au, t0.Add(61*time.Second), grace); len(a) != 1 || a[0].kind != "audio-silent" {
		t.Fatalf("audio: %v", kinds(a))
	}
}

func TestDailySummary(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
	now := since.Add(24 * time.Hour)
	s := formatSummary(map[string]int{"crash": 1, "et-relaunch": 3, "stream-up": 2, "hang-replay": 1}, since, now, 50*time.Hour)
	for _, want := range []string{"crashes 1", "ET relaunches 3", "stream outages 0", "uptime 2d 2h 0m", "hang-replay 1"} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary lacks %q: %s", want, s)
		}
	}
	if strings.Contains(s, "stream-up") {
		t.Fatalf("recovery events listed: %s", s)
	}
	if got := nextMidnight(time.Date(2026, 12, 2, 23, 59, 0, 0, time.Local)); got.Day() != 3 || got.Hour() != 0 {
		t.Fatalf("nextMidnight = %v", got)
	}
}

/* -------------------------------- updates -------------------------------- */

func TestNewerVersion(t *testing.T) {
	cases := []struct {
		cur, latest string
		want        bool
	}{
		{"v1.1.3", "v1.2.0", true}, {"v1.2.0", "v1.2.0", false}, {"v1.10.0", "v1.9.9", false},
		{"v1.2.0", "v1.2.1", true}, {"v1.9.0", "v2.0.0", true}, {"dev", "v9.9.9", false},
		{"v1.2.0", "garbage", false}, {"v1.2.0-rc1", "v1.2.0", false},
	}
	for _, c := range cases {
		if got := newerVersion(c.cur, c.latest); got != c.want {
			t.Errorf("newerVersion(%q,%q) = %v", c.cur, c.latest, got)
		}
	}
}

func TestParseSums(t *testing.T) {
	h := strings.Repeat("ab", 32)
	m := parseSums(strings.NewReader(h + "  wolftv-agent\n" + strings.ToUpper(h) + " *wolftv-agent.exe\nbad line\n"))
	if m["wolftv-agent"] != h || m["wolftv-agent.exe"] != h || len(m) != 2 {
		t.Fatalf("parsed %v", m)
	}
}

// fakeRelease serves a GitHub "latest release" with a binary and SHA256SUMS.
type fakeRelease struct {
	tag     string
	bin     []byte
	sums    string // "" = computed correctly; "-" = no SHA256SUMS asset
	srv     *httptest.Server
	restart string // tag passed to the restart hook
}

func newFakeRelease(t *testing.T, tag string, bin []byte, sums string) *fakeRelease {
	t.Helper()
	f := &fakeRelease{tag: tag, bin: bin, sums: sums}
	name := assetNameFor(runtime.GOOS)
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		assets := []releaseAsset{{Name: name, URL: f.srv.URL + "/bin", Size: int64(len(bin))}}
		if f.sums != "-" {
			assets = append(assets, releaseAsset{Name: "SHA256SUMS", URL: f.srv.URL + "/sums"})
		}
		json.NewEncoder(w).Encode(releaseInfo{Tag: tag, HTMLURL: "https://example/rel", Assets: assets})
	})
	mux.HandleFunc("/bin", func(w http.ResponseWriter, r *http.Request) { w.Write(bin) })
	mux.HandleFunc("/sums", func(w http.ResponseWriter, r *http.Request) {
		s := f.sums
		if s == "" {
			sum := sha256.Sum256(bin)
			s = hex.EncodeToString(sum[:]) + "  " + name + "\n"
		}
		io.WriteString(w, s)
	})
	oldURL, oldVerify, oldRestart, oldVer := updateLatestURL, updateVerifyFn, updateRestartFn, version
	updateLatestURL = f.srv.URL + "/latest"
	updateVerifyFn = func(exe string) (string, error) {
		b, _ := os.ReadFile(exe)
		if strings.HasPrefix(string(b), "BIN ") {
			return strings.TrimPrefix(string(b), "BIN "), nil // the fake binary "prints" its version
		}
		return "", fmt.Errorf("exec format error")
	}
	updateRestartFn = func(exe, tag string) error { f.restart = tag; return nil }
	version = "v1.1.3"
	t.Cleanup(func() {
		f.srv.Close()
		updateLatestURL, updateVerifyFn, updateRestartFn, version = oldURL, oldVerify, oldRestart, oldVer
		upd.mu.Lock()
		upd.latest, upd.notified, upd.lastErr = nil, "", ""
		upd.mu.Unlock()
	})
	return f
}

func fakeExe(t *testing.T) string {
	p := filepath.Join(t.TempDir(), assetNameFor(runtime.GOOS))
	os.WriteFile(p, []byte("BIN v1.1.3"), 0755)
	return p
}

func TestUpdateInstallHappyPath(t *testing.T) {
	f := newFakeRelease(t, "v1.2.0", []byte("BIN v1.2.0"), "")
	exe := fakeExe(t)
	tag, err := installUpdate(context.Background(), nil, exe)
	if err != nil || tag != "v1.2.0" {
		t.Fatalf("install: %q %v", tag, err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "BIN v1.2.0" {
		t.Fatalf("exe not replaced: %q", b)
	}
	if f.restart != "v1.2.0" {
		t.Fatal("restart hook not called")
	}
	if _, err := os.Stat(exe + ".new"); err == nil {
		t.Fatal(".new left behind")
	}
	if m := updateStatus(); m["latest"] != "v1.2.0" {
		t.Fatalf("status %v", m)
	}
}

func TestUpdateRefusesBadDownloads(t *testing.T) {
	cases := []struct {
		name, sums string
		bin        []byte
		want       string
	}{
		{"checksum mismatch", strings.Repeat("0", 64) + "  " + assetNameFor(runtime.GOOS) + "\n", []byte("BIN v1.2.0"), "checksum mismatch"},
		{"no SHA256SUMS", "-", []byte("BIN v1.2.0"), "no SHA256SUMS"},
		{"binary does not run", "", []byte("garbage"), "self-test"},
		{"binary reports wrong version", "", []byte("BIN v1.1.9"), "self-test"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeRelease(t, "v1.2.0", c.bin, c.sums)
			exe := fakeExe(t)
			_, err := installUpdate(context.Background(), nil, exe)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if b, _ := os.ReadFile(exe); string(b) != "BIN v1.1.3" {
				t.Fatalf("running exe changed: %q", b)
			}
			if _, err := os.Stat(exe + ".new"); err == nil {
				t.Fatal(".new left behind")
			}
			if f.restart != "" {
				t.Fatal("restarted after a refused update")
			}
		})
	}
}

func TestUpdateNotNewer(t *testing.T) {
	newFakeRelease(t, "v1.1.3", []byte("BIN v1.1.3"), "")
	if _, err := installUpdate(context.Background(), nil, fakeExe(t)); err == nil || !strings.Contains(err.Error(), "no newer") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpdateCheckCycleNotifyOnce(t *testing.T) {
	rec, _ := withWebhook(t)
	f := newFakeRelease(t, "v1.2.0", []byte("BIN v1.2.0"), "")
	oldMode := cfg.UpdateMode
	cfg.UpdateMode = "notify"
	defer func() { cfg.UpdateMode = oldMode }()

	updateCheckCycle(context.Background())
	updateCheckCycle(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	for len(rec.contents()) < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	got := rec.contents()
	if len(got) != 1 || !strings.Contains(got[0], "v1.2.0 available") {
		t.Fatalf("notify: %v", got)
	}
	if f.restart != "" {
		t.Fatal("notify mode installed the update")
	}
}

func TestUpdateCheckCycleAuto(t *testing.T) {
	f := newFakeRelease(t, "v1.2.0", []byte("BIN v1.2.0"), "")
	exe := fakeExe(t)
	oldMode, oldExe := cfg.UpdateMode, updateExeFn
	cfg.UpdateMode = "auto"
	updateExeFn = func() (string, error) { return exe, nil }
	defer func() { cfg.UpdateMode, updateExeFn = oldMode, oldExe }()

	updateCheckCycle(context.Background())
	if b, _ := os.ReadFile(exe); string(b) != "BIN v1.2.0" || f.restart != "v1.2.0" {
		t.Fatalf("auto mode did not install: exe %q restart %q", b, f.restart)
	}
}

// The update endpoints through the HTTP handlers (as the panel uses them).
func TestUpdateHTTP(t *testing.T) {
	withTestInstance(t)
	f := newFakeRelease(t, "v1.2.0", []byte("BIN v1.2.0"), "")
	exe := fakeExe(t)
	oldExe := updateExeFn
	updateExeFn = func() (string, error) { return exe, nil }
	defer func() { updateExeFn = oldExe }()

	code, m := callLocal(handleUpdate, "GET", "/update?check=1", nil)
	if code != 200 || m["available"] != true || m["latest"] != "v1.2.0" || m["current"] != "v1.1.3" {
		t.Fatalf("GET /update: %d %v", code, m)
	}
	if out := run("update"); !strings.Contains(out, "v1.2.0 is available") {
		t.Fatalf("console update: %q", out)
	}
	if code, _ := callLocal(handleUpdateInstall, "GET", "/update/install", nil); code != 405 {
		t.Fatalf("GET install: %d", code)
	}
	if out := run("update install"); !strings.Contains(out, "update install: ok -> v1.2.0") {
		t.Fatalf("console install: %q", out)
	}
	if f.restart != "v1.2.0" {
		t.Fatal("not restarted")
	}
}

func TestAlertTestEndpoint(t *testing.T) {
	withTestInstance(t)
	old := cfg.AlertWebhookURL
	cfg.AlertWebhookURL = ""
	if out := run("alert test"); !strings.Contains(out, "alert_webhook_url is not set") {
		t.Fatalf("no webhook: %q", out)
	}
	cfg.AlertWebhookURL = old
	rec, _ := withWebhook(t)
	if out := run("alert test"); !strings.Contains(out, "alert test: ok") {
		t.Fatalf("alert test: %q", out)
	}
	if got := rec.contents(); len(got) != 1 || !strings.Contains(got[0], "test alert") {
		t.Fatalf("webhook got %v", got)
	}
}
