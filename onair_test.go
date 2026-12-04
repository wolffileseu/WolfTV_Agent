package main

import (
	"testing"
	"time"
)

func TestOnAirPlayer(t *testing.T) {
	plCache.Lock()
	oldP, oldPi, oldS, oldAt := plCache.players, plCache.pings, plCache.server, plCache.at
	plCache.players = []pipePlayer{{Slot: 2, Name: "^1Ram^7bo", Team: 1}, {Slot: 4, Name: "Cam", Team: 3}, {Slot: 5, Name: "Joe", Team: 2}}
	plCache.at = time.Now()
	plCache.refreshing = true // no background query in the test
	plCache.Unlock()
	defer func() {
		plCache.Lock()
		plCache.players, plCache.pings, plCache.server, plCache.at, plCache.refreshing = oldP, oldPi, oldS, oldAt, false
		plCache.Unlock()
	}()

	p := onAirPlayer(2)
	if p == nil || p["team"] != "axis" || p["name"] != "^1Ram^7bo" || p["name_clean"] != "Rambo" {
		t.Fatalf("slot 2 -> %v", p)
	}
	if p := onAirPlayer(5); p == nil || p["team"] != "allies" {
		t.Fatalf("slot 5 -> %v", p)
	}
	for _, s := range []int{-1, 4, 9} { // free cam, spectator, unknown
		if p := onAirPlayer(s); p != nil {
			t.Fatalf("slot %d -> %v, want nil", s, p)
		}
	}

	three, free := 3, -1
	if got := liveFollowSlot(Telemetry{FollowSlot: &three}, "x", 7); got != 3 {
		t.Fatalf("engine slot: %d", got)
	}
	if got := liveFollowSlot(Telemetry{FollowSlot: &free}, "x", 7); got != -1 {
		t.Fatalf("free cam: %d", got)
	}
	if got := liveFollowSlot(Telemetry{}, "x", 7); got != 7 {
		t.Fatalf("old client, director pick: %d", got)
	}
	if got := liveFollowSlot(Telemetry{}, "", 7); got != -1 {
		t.Fatalf("no target: %d", got)
	}
}
