package main

import (
	"strings"
	"testing"
)

func TestFFmpegArgsAndMask(t *testing.T) {
	url := "rtmp://live.twitch.tv/app/live_123_SECRET"
	base := ffOpts{Display: ":140", URL: url, W: 1280, H: 720, FPS: 30, Kbps: 3500, Preset: "veryfast", Encoder: "x264"}
	a := strings.Join(ffmpegArgs(base), " ")
	for _, want := range []string{"-f x11grab", "-video_size 1280x720", "-i :140.0+0,0", "-framerate 30", "-b:v 3500k",
		"-bufsize 7000k", "-g 60", "anullsrc", "-vf scale=1280:720 -c:v libx264 -preset veryfast", "-sc_threshold 0", "-f flv " + url} {
		if !strings.Contains(a, want) {
			t.Errorf("x264 args lack %q:\n%s", want, a)
		}
	}
	cases := map[string][]string{
		"nvenc": {"-c:v h264_nvenc", "format=yuv420p"},
		"vaapi": {"-vaapi_device /dev/dri/renderD128", "format=nv12,hwupload", "-c:v h264_vaapi"},
		"qsv":   {"-c:v h264_qsv"},
		"amf":   {"-c:v h264_amf"},
	}
	for enc, wants := range cases {
		o := base
		o.Encoder, o.Render = enc, "/dev/dri/renderD128"
		a := strings.Join(ffmpegArgs(o), " ")
		for _, want := range wants {
			if !strings.Contains(a, want) {
				t.Errorf("%s args lack %q:\n%s", enc, want, a)
			}
		}
		if strings.Contains(a, "libx264") || strings.Contains(a, "sc_threshold") {
			t.Errorf("%s args carry x264 options:\n%s", enc, a)
		}
	}
	w := base
	w.Windows, w.Title = true, "WolfTV-1"
	if a := strings.Join(ffmpegArgs(w), " "); !strings.Contains(a, "-f gdigrab") || !strings.Contains(a, "-i title=WolfTV-1") || strings.Contains(a, "x11grab") {
		t.Errorf("windows args:\n%s", a)
	}
	if m := maskStreamURL(url); m != "rtmp://live.twitch.tv/app/****" || strings.Contains(m, "SECRET") {
		t.Fatalf("mask: %q", m)
	}
	if got := x11Input("localhost:10.0", 0, 0); got != "localhost:10.0+0,0" {
		t.Fatalf("x11Input: %q", got)
	}
	o := base
	o.X, o.Y = 1, 1
	if a := strings.Join(ffmpegArgs(o), " "); !strings.Contains(a, "-i :140.0+1,1") {
		t.Fatalf("offset not grabbed:\n%s", a)
	}
}

func TestPickEncoder(t *testing.T) {
	for _, c := range []struct {
		want   string
		usable []string
		got    string
		note   bool
	}{
		{"auto", []string{"x264"}, "x264", false},
		{"auto", []string{"x264", "vaapi"}, "vaapi", false},
		{"auto", []string{"x264", "vaapi", "nvenc"}, "nvenc", false},
		{"", nil, "x264", false},
		{"x264", []string{"x264", "nvenc"}, "x264", false},
		{"nvenc", []string{"x264"}, "x264", true},
		{"qsv", []string{"x264", "amf"}, "amf", true},
	} {
		got, note := pickEncoder(c.want, c.usable)
		if got != c.got || (note != "") != c.note {
			t.Errorf("pickEncoder(%q, %v) = %q, %q; want %q (note %v)", c.want, c.usable, got, note, c.got, c.note)
		}
	}
}

func TestStreamSettingsValidateAndOverlay(t *testing.T) {
	bad := []StreamSettings{{Resolution: "999p"}, {FPS: 5}, {FPS: 120}, {BitrateKbps: 100}, {Encoder: "h265"}, {Preset: "slow"}, {GPURender: "yes"}}
	for _, s := range bad {
		if err := validStreamSettings(&s); err == nil {
			t.Errorf("%+v accepted", s)
		}
	}
	s := StreamSettings{Resolution: " 480P ", FPS: 60, Encoder: "NVENC", GPURender: "Off"}
	if err := validStreamSettings(&s); err != nil || s.Resolution != "480p" || s.Encoder != "nvenc" || s.GPURender != "off" {
		t.Fatalf("normalise: %+v %v", s, err)
	}
	sset.Lock()
	saved := sset.cur
	sset.cur = s
	sset.Unlock()
	defer func() { sset.Lock(); sset.cur = saved; sset.Unlock() }()
	c := Config{Resolution: "1080p", StreamBitrateKbps: 6000}
	applyStreamOverlay(&c)
	if c.Resolution != "480p" || c.StreamFPS != 60 || c.StreamBitrateKbps != 6000 || c.StreamEncoder != "nvenc" ||
		c.StreamPreset != "veryfast" || c.GPURender != "off" {
		t.Fatalf("overlay: %+v", c)
	}
	if wh := resolutionPresets["540p"]; wh != [2]int{960, 540} {
		t.Fatalf("540p preset %v", wh)
	}
}

func TestVendorMapping(t *testing.T) {
	for in, want := range map[string]string{"0x10de": "nvidia", "0x8086": "intel", "0x1002": "amd", "0x1af4": "virtual", "0x1234": "virtual"} {
		if g := vendorFromPCI(in); g != want {
			t.Errorf("pci %s -> %s", in, g)
		}
	}
	for in, want := range map[string]string{"NVIDIA GeForce RTX 3060": "nvidia", "Intel(R) UHD Graphics 630": "intel",
		"AMD Radeon(TM) Graphics": "amd", "Microsoft Basic Display Adapter": "virtual", "Parsec Virtual Display Adapter": "virtual"} {
		if g := vendorFromName(in); g != want {
			t.Errorf("name %q -> %s", in, g)
		}
	}
}

func TestFFmpegAudioAndDshow(t *testing.T) {
	o := ffOpts{Display: ":140", URL: "rtmp://x/app/k", W: 1280, H: 720, FPS: 30, Kbps: 3500, Preset: "veryfast", Encoder: "x264",
		Audio: []string{"-f", "pulse", "-i", "wolftv.monitor"}}
	a := strings.Join(ffmpegArgs(o), " ")
	if !strings.Contains(a, "-f pulse -i wolftv.monitor -map 0:v -map 1:a") || strings.Contains(a, "anullsrc") || !strings.Contains(a, "aresample") {
		t.Fatalf("pulse audio args:\n%s", a)
	}
	o.Audio = nil
	if a := strings.Join(ffmpegArgs(o), " "); !strings.Contains(a, "anullsrc") {
		t.Fatalf("silent fallback missing:\n%s", a)
	}
	out := `[dshow @ 000001] "OBS Virtual Camera" (video)
[dshow @ 000001]   Alternative name "@device_sw_{860BB310}"
[dshow @ 000001] "Microphone (Realtek(R) Audio)" (audio)
[dshow @ 000001] "CABLE Output (VB-Audio Virtual Cable)" (audio)
[dshow @ 000001]   Alternative name "@device_cm_{33D9A762}"`
	devs := dshowAudioDevices(out)
	if len(devs) != 2 || devs[1] != "CABLE Output (VB-Audio Virtual Cable)" {
		t.Fatalf("dshow devices %q", devs)
	}
	if d := pickDshowDevice(devs, "cable output"); d != devs[1] {
		t.Fatalf("pick %q", d)
	}
	if d := pickDshowDevice(devs, "Voicemeeter"); d != "" {
		t.Fatalf("pick unknown %q", d)
	}
}

func TestIsOurGrab(t *testing.T) {
	ours := ffmpegArgs(ffOpts{Display: ":140", X: 1, Y: 1, URL: "rtmp://x/app/OLD", W: 1280, H: 720, FPS: 30, Kbps: 3500, Preset: "veryfast"})
	if !isOurGrab(append([]string{"ffmpeg"}, ours...), ":140", "WolfTV-1", false) {
		t.Fatal("own grab not recognised")
	}
	other := ffmpegArgs(ffOpts{Display: ":99", URL: "rtmp://x/app/K", W: 1280, H: 720, FPS: 30, Kbps: 3500, Preset: "veryfast"})
	if isOurGrab(append([]string{"ffmpeg"}, other...), ":140", "WolfTV-1", false) {
		t.Fatal("another display's grab matched")
	}
	if isOurGrab([]string{"ffmpeg", "-i", "movie.mp4", ":140.0+0,0"}, ":140", "WolfTV-1", false) {
		t.Fatal("non-x11grab matched")
	}
	win := []string{"ffmpeg.exe", "ffmpeg -f gdigrab -i title=WolfTV-1 -f flv rtmp://x"}
	if !isOurGrab(win, "", "WolfTV-1", true) || isOurGrab(win, "", "WolfTV-Replay", true) {
		t.Fatal("windows match")
	}
}
