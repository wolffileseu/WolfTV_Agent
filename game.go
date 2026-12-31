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

// etCameraCvars are set on every ET camera: b_backupcvars 0 stops ETPro from
// writing a new etpro/cvar_backup<N>.cfg each time its sv_cvar check corrects
// a cvar (ETPro 3.2.6 cgame, cvar b_backupcvars default "1", backup writer
// "cvar_backup%d.cfg"); snaps 40 / rate 90000 let a server send every
// snapshot it has (each server clamps them to its own sv_fps / sv_maxRate).
// ETPro reads b_backupcvars only; other mods ignore it.
var etCameraCvars = [][2]string{{"b_backupcvars", "0"}, {"snaps", "40"}, {"rate", "90000"}}

// withETCameraCvars adds etCameraCvars to an ET argument list where it does
// not set them already (a value in et_args always wins). Not for RTCW. Pure
// apart from cfg.Game (tested).
func withETCameraCvars(args []string) []string {
	if normGame(cfg.Game) != GameET {
		return args
	}
	for _, kv := range etCameraCvars {
		if argValue(args, kv[0]) == "" {
			args = append(args, "+set", kv[0], kv[1])
		}
	}
	return args
}
