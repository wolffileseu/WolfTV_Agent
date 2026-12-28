package main

import "strings"

// Games the camera client can play. The WolfTV ET client (ET:Legacy based)
// and the WolfTV RTCW client (iortcw based) speak the same pipe protocol, so
// almost everything is shared; the differences live here.
const (
	GameET   = "et"
	GameRTCW = "rtcw"
)

// normGame maps the config's "game" to a known value ("" and unknown = et).
func normGame(g string) string {
	switch strings.ToLower(strings.TrimSpace(g)) {
	case GameRTCW, "wolf", "wolfmp", "iortcw":
		return GameRTCW
	default:
		return GameET
	}
}

// specCommands are the console lines that make the camera a spectator after
// it joined a map. RTCW opens its limbo menu (team selection) for a
// spectator, which would cover the stream picture, so it is closed again.
func specCommands() []string {
	if cfg.Game == GameRTCW {
		return []string{"team s", "CloseLimboMenu"}
	}
	return []string{"team s"}
}
