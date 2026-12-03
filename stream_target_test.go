package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidStreamTarget(t *testing.T) {
	ok := []struct {
		in   StreamTarget
		want string
	}{
		{StreamTarget{Service: "twitch", Key: "live_123_abc"}, "rtmp://live.twitch.tv/app/live_123_abc"},
		{StreamTarget{Service: " YouTube ", Key: "abcd-efgh"}, "rtmp://a.rtmp.youtube.com/live2/abcd-efgh"},
		{StreamTarget{Service: "kick", Server: "rtmps://x.global-contribute.live-video.net:443/app/", Key: "sk_us"}, "rtmps://x.global-contribute.live-video.net:443/app/sk_us"},
		{StreamTarget{Service: "custom", Server: "rtmp://10.0.0.5/live/test"}, "rtmp://10.0.0.5/live/test"},
	}
	for _, c := range ok {
		in := c.in
		if err := validStreamTarget(&in); err != nil {
			t.Fatalf("%+v: %v", c.in, err)
		}
		if got := targetURL(in); got != c.want {
			t.Errorf("%+v -> %q, want %q", c.in, got, c.want)
		}
	}
	bad := []StreamTarget{
		{Service: "facebook", Key: "x"},
		{Service: "twitch"},                                   // no key
		{Service: "kick", Key: "x"},                           // kick needs its server
		{Service: "custom", Server: "http://x/app", Key: "k"}, // not rtmp
		{Service: "custom", Server: "rtmp://host"},            // no key, no path
		{Service: "twitch", Key: "a b"},
		{Service: "twitch", Key: "a/b"},
		{Service: "custom", Server: "rtmp://host/app\"; rm", Key: "k"},
	}
	for _, b := range bad {
		in := b
		if err := validStreamTarget(&in); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
}

func TestSplitStreamURL(t *testing.T) {
	s, k := splitStreamURL("rtmp://live.twitch.tv/app/live_1")
	if s != "rtmp://live.twitch.tv/app" || k != "live_1" {
		t.Fatalf("%q %q", s, k)
	}
}

func TestFFLogLine(t *testing.T) {
	m, db, msg := ffLogLine("[Parsed_ametadata_3 @ 0x7f] [info] lavfi.astats.Overall.Peak_level=-18.06")
	if !m || db != -18.06 || msg != "" {
		t.Fatalf("level line: %v %v %q", m, db, msg)
	}
	if m, db, _ = ffLogLine("[Parsed_ametadata_3 @ 0x7f] [info] lavfi.astats.Overall.Peak_level=-inf"); !m || db != -120 {
		t.Fatalf("silence: %v %v", m, db)
	}
	if m, _, msg = ffLogLine("[info] Output #0, flv, to 'rtmp://x/app/SECRET':"); m || msg != "" {
		t.Fatalf("info line kept: %q", msg)
	}
	if _, _, msg = ffLogLine("[Parsed_ametadata_3 @ 0x1] [info] frame:1    pts:9600"); msg != "" {
		t.Fatalf("frame line kept: %q", msg)
	}
	if _, _, msg = ffLogLine("[flv @ 0x55] [error] Failed to update header with correct duration."); msg != "[flv @ 0x55] Failed to update header with correct duration." {
		t.Fatalf("error line: %q", msg)
	}
	if _, _, msg = ffLogLine("Connection refused"); msg != "Connection refused" {
		t.Fatalf("untagged: %q", msg)
	}
}

func TestFFmpegArgsMeter(t *testing.T) {
	o := ffOpts{Display: ":99", W: 1280, H: 720, FPS: 30, Kbps: 3500, Preset: "veryfast", URL: "rtmp://x/app/k"}
	silent := strings.Join(ffmpegArgs(o), " ")
	if strings.Contains(silent, "astats") || !strings.Contains(silent, "level+info") {
		t.Fatalf("silent track must not be measured: %s", silent)
	}
	o.Audio = []string{"-f", "pulse", "-i", "wolftv.monitor"}
	if a := strings.Join(ffmpegArgs(o), " "); !strings.Contains(a, "aresample=async=1000"+meterFilter) {
		t.Fatalf("no meter: %s", a)
	}
}

func TestPreviewArgs(t *testing.T) {
	a := strings.Join(previewArgs(ffOpts{Display: ":99", X: 1, Y: 1, W: 1280, H: 720}, 640), " ")
	for _, want := range []string{"-video_size 1280x720", ":99.0+1,1", "-frames:v 1", "scale=1280:720,scale=640:-2", "mjpeg", "pipe:1"} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in %s", want, a)
		}
	}
	w := strings.Join(previewArgs(ffOpts{Windows: true, Title: "WolfTV-1", W: 1280, H: 720, Overlay: overlayParts{Logo: true, H: 720}}, 960), " ")
	if !strings.Contains(w, "gdigrab") || !strings.Contains(w, "title=WolfTV-1") || !strings.Contains(w, "movie=logo.png") {
		t.Errorf("windows: %s", w)
	}
}

func TestHealthFFmpegStreamDown(t *testing.T) {
	var h healthWatch
	t0 := time.Unix(1000, 0)
	grace := 60 * time.Second
	in := healthInput{ok: true, desired: true, etRunning: true, pipeUp: true, obsOff: true, ffmpeg: true}
	if a := h.step(in, t0, grace); len(a) != 0 {
		t.Fatalf("early: %v", a)
	}
	a := h.step(in, t0.Add(61*time.Second), grace)
	if len(a) != 1 || a[0].kind != "stream-down" {
		t.Fatalf("want stream-down, got %v", a)
	}
	in.streaming = true
	if a = h.step(in, t0.Add(70*time.Second), grace); len(a) != 1 || a[0].kind != "stream-up" {
		t.Fatalf("want stream-up, got %v", a)
	}
}

// The full URL of a custom target carries the key: GET /stream/target masks
// it, and the panel posting that masked value back keeps the real one.
func TestStreamTargetServerMaskedAndKept(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldCfg := configPath, cfg
	defer func() {
		configPath, cfg = oldPath, oldCfg
		stgt.Lock()
		stgt.cur = nil
		stgt.Unlock()
	}()
	configPath = filepath.Join(dir, "config.json")
	off := false
	cfg.ObsEnabled = &off
	if _, err := updateStreamTarget([]byte(`{"service":"custom","server":"rtmp://ingest.example/live/secretkey"}`)); err != nil {
		t.Fatal(err)
	}
	shown := serverForPanel(*stgt.cur)
	if strings.Contains(shown, "secretkey") {
		t.Fatalf("key shown: %s", shown)
	}
	if _, err := updateStreamTarget([]byte(`{"service":"custom","server":"` + shown + `"}`)); err != nil {
		t.Fatal(err)
	}
	if stgt.cur.Server != "rtmp://ingest.example/live/secretkey" {
		t.Fatalf("stored server = %s", stgt.cur.Server)
	}
	if _, err := updateStreamTarget([]byte(`{"service":"custom","server":"rtmp://other.example/live/****"}`)); err == nil {
		t.Fatal("masked URL for a new host accepted")
	}
	if got := serverForPanel(StreamTarget{Service: "twitch", Server: "rtmp://live.twitch.tv/app", Key: "k"}); got != "rtmp://live.twitch.tv/app" {
		t.Fatalf("plain ingest masked: %s", got)
	}
}
