package main

import (
	"reflect"
	"testing"
)

func TestNormGame(t *testing.T) {
	for in, want := range map[string]string{"": GameET, "et": GameET, "ET": GameET, "xyz": GameET,
		"rtcw": GameRTCW, " RTCW ": GameRTCW, "iortcw": GameRTCW, "wolfmp": GameRTCW} {
		if got := normGame(in); got != want {
			t.Errorf("normGame(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSpecCommands(t *testing.T) {
	old := cfg.Game
	defer func() { cfg.Game = old }()
	cfg.Game = GameET
	if got := specCommands(); !reflect.DeepEqual(got, []string{"team s"}) {
		t.Errorf("et: %v", got)
	}
	cfg.Game = GameRTCW
	if got := specCommands(); !reflect.DeepEqual(got, []string{"team s", "CloseLimboMenu"}) {
		t.Errorf("rtcw: %v", got)
	}
	if _, err := flagPNG("axis"); err == nil {
		t.Error("rtcw must not serve flags")
	}
	if !isProtectedEtmain("main") || !isProtectedEtmain("ETMAIN") || isProtectedEtmain("nitmod") {
		t.Error("base folders must be protected")
	}
}
