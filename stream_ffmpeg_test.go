package main

import (
	"strings"
	"testing"
)

func TestFFmpegArgsAndMask(t *testing.T) {
	a := strings.Join(ffmpegArgs(":140", "rtmp://live.twitch.tv/app/live_123_SECRET", 1280, 720, 30, 3500, "veryfast"), " ")
	for _, want := range []string{"-f x11grab", "-video_size 1280x720", "-i :140.0+0,0", "-framerate 30", "-b:v 3500k",
		"-bufsize 7000k", "-g 60", "anullsrc", "-c:v libx264 -preset veryfast", "-f flv rtmp://live.twitch.tv/app/live_123_SECRET"} {
		if !strings.Contains(a, want) {
			t.Errorf("ffmpeg args lack %q:\n%s", want, a)
		}
	}
	if m := maskStreamURL("rtmp://live.twitch.tv/app/live_123_SECRET"); m != "rtmp://live.twitch.tv/app/****" || strings.Contains(m, "SECRET") {
		t.Fatalf("mask: %q", m)
	}
	if got := x11Input("localhost:10.0"); got != "localhost:10.0+0,0" {
		t.Fatalf("x11Input: %q", got)
	}
}
