package main

import "testing"

func TestIRCSafe(t *testing.T) {
	line, ok := twitchLineForGameChat("evil\r\nPRIVMSG #other :spam", "hi", false)
	if !ok {
		t.Fatal("no line")
	}
	if got := ircSafe(line); got != "🎮 evilPRIVMSG #other :spam: hi" {
		t.Fatalf("ircSafe = %q", got)
	}
	if ircSafe("\r\n\x00") != "" {
		t.Fatal("control-only line kept")
	}
}
