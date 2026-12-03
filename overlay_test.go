package main

import (
	"image"
	"strings"
	"testing"
)

func TestScreenTarget(t *testing.T) {
	cases := []struct {
		want             string
		bc, live, replay bool
		state, expect    string
	}{
		{"live", true, true, false, "active", "live"},
		{"live", true, true, false, "loading", "live"},
		{"live", true, true, false, "connecting", "standby"},
		{"live", true, false, false, "active", "standby"},
		{"live", false, true, false, "active", "standby"},
		{"replay", true, true, true, "active", "replay"},
		{"replay", true, true, false, "active", "standby"},
		{"standby", true, true, true, "active", "standby"},
	}
	for _, c := range cases {
		if got := screenTarget(c.want, c.bc, c.live, c.replay, c.state); got != c.expect {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

func TestOverlayTexts(t *testing.T) {
	top, bottom := overlayTexts("live", true, "^1Wolf^7Files ^2#1", "supply", "^3Player^7One")
	if top != "WolfFiles #1  |  supply" || bottom != "Following: PlayerOne" {
		t.Fatalf("%q %q", top, bottom)
	}
	if top, bottom = overlayTexts("standby", false, "x", "y", "z"); top != "Back soon" || bottom != "" {
		t.Fatalf("%q %q", top, bottom)
	}
	if top, _ = overlayTexts("replay", true, "", "", ""); top != "REPLAY" {
		t.Fatal(top)
	}
}

func TestOverlayFilter(t *testing.T) {
	if got := overlayFilter(overlayParts{H: 720}, "scale=1280:720", ",format=yuv420p"); got != "scale=1280:720,format=yuv420p" {
		t.Fatal(got)
	}
	got := overlayFilter(overlayParts{Text: true, Logo: true, H: 720}, "scale=1280:720", ",format=nv12,hwupload")
	for _, want := range []string{"movie=logo.png[lg];[in]scale=1280:720,drawtext=", "textfile=top.txt", "textfile=bottom.txt",
		"[b];[b][lg]overlay=x=W-w-20:y=20,format=nv12,hwupload[out]", "fontsize=27"} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q missing in %s", want, got)
		}
	}
	got = overlayFilter(overlayParts{Text: true, H: 1080}, "scale=1920:1080", "")
	if strings.Contains(got, "movie=") || !strings.HasPrefix(got, "scale=1920:1080,drawtext=") {
		t.Fatal(got)
	}
}

func TestFitRect(t *testing.T) {
	if r := fitRect(640, 320, 1000, 1000, false); r != image.Rect(0, 250, 1000, 750) {
		t.Fatal(r)
	}
	if r := fitRect(640, 320, 1000, 1000, true); r != image.Rect(-500, 0, 1500, 1000) {
		t.Fatal(r)
	}
}

func TestStandbyImage(t *testing.T) {
	img := standbyImage(320, 180)
	if img.Bounds().Dx() != 320 {
		t.Fatal("size")
	}
	// the logo is drawn in the middle: not all background
	c := img.RGBAAt(160, 90)
	bg := img.RGBAAt(2, 2)
	if c == bg {
		t.Fatal("logo not drawn")
	}
}
