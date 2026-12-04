package main

import (
	"strings"
	"time"
)

// The player on air for the overlay's name bar: slot, name (with ET colour
// codes) and team, from the live camera's player list (/players cache). The
// list is refreshed in the background when it is older than onAirRefresh, so
// /status never waits on the pipe.

const onAirRefresh = 5 * time.Second

// liveFollowSlot is the slot a camera shows: the engine's following_slot when
// the client reports it (-1 = free cam), else the director's pick, else -1.
func liveFollowSlot(t Telemetry, target string, targetSlot int) int {
	if t.FollowSlot != nil {
		return *t.FollowSlot
	}
	if target != "" {
		return targetSlot
	}
	return -1
}

// onAirPlayer is {slot, name, name_clean, team} of the player in slot, or nil
// when the camera is in free cam or the slot is not in a fresh player list.
func onAirPlayer(slot int) map[string]any {
	if slot < 0 {
		return nil
	}
	plCache.Lock()
	players, at := plCache.players, plCache.at
	if time.Since(at) > onAirRefresh && !plCache.refreshing {
		plCache.refreshing = true
		goGuarded("players-refresh", refreshPlayersCache)
	}
	plCache.Unlock()
	if at.IsZero() || time.Since(at) > playersMaxAge {
		return nil
	}
	for _, p := range players {
		if p.Slot != slot {
			continue
		}
		team := teamName(p.Team)
		if team == "spec" {
			return nil // a spectator is never "on air"
		}
		return map[string]any{
			"slot":       p.Slot,
			"name":       strings.TrimSpace(p.Name),
			"name_clean": cleanName(p.Name),
			"team":       team,
		}
	}
	return nil
}

// teamName maps the client's team number to the API's word.
func teamName(t int) string {
	switch t {
	case 1:
		return "axis"
	case 2:
		return "allies"
	}
	return "spec"
}
