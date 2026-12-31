package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"runtime"
	"sync"
)

type Config struct {
	Listen    string   `json:"listen"`      // "0.0.0.0:8788"
	Token     string   `json:"token"`       // bearer token (min 16)
	EtPath    string   `json:"et_path"`     // "C:\\ETLegacy\\wolftv.exe"
	EtExeName string   `json:"et_exe_name"` // "wolftv.exe"
	EtArgs    []string `json:"et_args"`     // extra args
	// Game the camera client plays: "et" (WolfTV ET client, default) or
	// "rtcw" (WolfTV RTCW client, iortcw based). See game.go.
	Game string `json:"game"`
	// Resolution preset (480p|540p|720p|900p|1080p|1440p|2160p) translated into r_mode/
	// r_customwidth/r_customheight at launch, for both instances. Explicit
	// r_custom* in et_args wins. "" = leave et_args untouched.
	Resolution string `json:"resolution"`
	ObsPath    string `json:"obs_path"` // obs64.exe ("" = never launch)
	// ObsArgs are extra command-line arguments when the agent launches OBS,
	// e.g. ["--multi", "--portable"] for a second OBS (second game/channel).
	ObsArgs         []string `json:"obs_args"`
	ObsAddr         string   `json:"obs_addr"`          // "localhost:4455"
	ObsPassword     string   `json:"obs_password"`      // "" = none
	ObsBrowserInput string   `json:"obs_browser_input"` // overlay source name, "" = skip
	KillObsOnStop   bool     `json:"kill_obs_on_stop"`
	// ObsEnabled false runs the agent without OBS (headless Linux test box):
	// ET, director, chat, replays work; no stream, scenes and preview are no-ops.
	ObsEnabled *bool `json:"obs_enabled,omitempty"`
	// Streaming without OBS (Linux, obs_enabled false): ffmpeg grabs the X
	// display ET draws into and pushes to stream_url (rtmp://.../app/<key>).
	StreamURL         string `json:"stream_url"`
	StreamBitrateKbps int    `json:"stream_bitrate_kbps"` // 3500
	StreamFPS         int    `json:"stream_fps"`          // 30
	StreamPreset      string `json:"stream_preset"`       // x264 preset, veryfast
	FFmpegPath        string `json:"ffmpeg_path"`         // "ffmpeg" (PATH)
	// Encoder: auto (best tested one: nvenc > vaapi > qsv > amf > x264) or
	// x264 | nvenc | vaapi | qsv | amf. GPU rendering of ET (Linux, VirtualGL):
	// auto (when a real GPU and vglrun exist) | on | off. Both, plus resolution,
	// fps, bitrate and preset, can be overridden from the panel (stream.json).
	StreamEncoder string `json:"stream_encoder"`
	GPURender     string `json:"gpu_render"`

	// OBS scenes used for cutting the broadcast
	SceneLive    string `json:"scene_live"`    // main scene (default "Live")
	SceneReplay  string `json:"scene_replay"`  // replay scene, "" = replay cut disabled
	SceneStandby string `json:"scene_standby"` // standby/idle scene, "" = disabled
	// Camera angles (angles.json, panel): OBS scenes for angle 2..4 (default
	// "<scene_live> 2" ...), and the first pipe port of the extra angle ETs
	// (0 = pipe_addr's port + 10).
	SceneAngles   []string `json:"scene_angles"`
	AnglePipeBase int      `json:"angle_pipe_base"`

	// pipeline to the modified ET client (cl_wtvPort)
	PipeAddr string `json:"pipe_addr"` // "127.0.0.1:8790", "" = pipeline off

	// --- second (replay) ET instance -----------------------------------
	// A separate, non-streaming ET process used to play back recorded demo
	// segments around a highlight while the LIVE instance keeps streaming.
	// Everything here is inert unless replay_enabled is true; a failure in
	// the replay path never touches the live instance.
	ReplayEnabled  bool   `json:"replay_enabled"`
	ReplayPipeAddr string `json:"replay_pipe_addr"` // replay instance's cl_wtvPort pipe, e.g. "127.0.0.1:8791"
	// ReplayHomepath is DEPRECATED and ignored. The replay instance must run
	// under the SAME fs_homepath as the live instance -- a separate homepath
	// has none of the pk3s the demos need and playback fails with a checksum
	// error. The two are separated by ET profile (ReplayProfile) instead.
	ReplayHomepath string `json:"replay_homepath"`
	// ReplayProfile is the replay instance's cl_profile, so its profile.pid and
	// startup config exec do not collide with the live instance's in the shared
	// homepath (default "wolftv-replay").
	ReplayProfile       string  `json:"replay_profile"`
	ReplayIdleStopSec   int     `json:"replay_idle_stop_sec"`  // stop the warm replay instance after this idle time (default 300)
	ReplayPreSec        int     `json:"replay_pre_sec"`        // seconds of demo before the highlight (default 8)
	ReplayPostSec       int     `json:"replay_post_sec"`       // seconds of demo after the highlight (default 5)
	ReplaySpeed         float64 `json:"replay_speed"`          // playback timescale during the window, <1 = slow-mo (default 0.4)
	ReplaySeekTimescale int     `json:"replay_seek_timescale"` // fast-forward timescale while seeking (default 8)
	ReplayTitle         string  `json:"replay_title"`          // SDL/window title for the replay instance (default "WolfTV-Replay")
	// ReplaySeekMode selects how the replay seeks to the highlight:
	//   "timescale"   (default) play at ReplaySeekTimescale for a wall-clock-
	//                 estimated duration -- the known-working manual path.
	//   "fastforward" use the client's parse-level `fastforward` command, which
	//                 advances demo server time directly (accurate, near-instant).
	//                 Better on paper but unverified live; try it with an A/B.
	ReplaySeekMode string `json:"replay_seek_mode"`

	// The replay instance plays demos recorded by the LIVE instance out of one
	// demo root under the shared fs_homepath, with a per-mod sub-directory
	// (<root>/<mod>/wtv_<map>_<svtime>.dm_84). The agent needs the live homepath
	// (auto-detected from et_args' +set fs_homepath) and the root's name; the
	// mod comes from the demo segment itself, never from config.
	LiveHomepath  string `json:"live_homepath"`   // "" = auto-detect from et_args
	ReplayDemoDir string `json:"replay_demo_dir"` // demo root under fs_homepath (matches cl_wtvDemoPath, default "wtvdemos")
	// FsGame is DEPRECATED and unused: demo paths are no longer fs_game-relative
	// and the mod to launch the replay instance with is reported per demo
	// segment. Kept only to warn when an old config still sets it.
	FsGame string `json:"fs_game"`

	// dry_run exercises the whole replay orchestration WITHOUT spawning ET or
	// touching OBS: every command/scene-cut/sleep is logged instead. Lets the
	// flow be tested on a dev machine. Also settable with the -dry-run flag.
	DryRun bool `json:"dry_run"`

	// director (brain lives here in Go)
	DirMinSec    int  `json:"dir_min_sec"`    // min sec between camera switches (120)
	DirMaxSec    int  `json:"dir_max_sec"`    // max sec (300)
	PreferHumans bool `json:"prefer_humans"`  // humans before bots
	SpecDelaySec int  `json:"spec_delay_sec"` // wait after map join before "team s" (5)

	// watchdog
	WatchName        string `json:"watch_name"`         // fallback check w/o pipeline
	WatchIntervalSec int    `json:"watch_interval_sec"` // 60
	WatchFailLimit   int    `json:"watch_fail_limit"`   // 3
	TeleTimeoutSec   int    `json:"tele_timeout_sec"`   // pipeline silence -> restart (30)

	// hang protection (never block on a wedged ET / OBS / HTTP client)
	PipeTimeoutSec        int  `json:"pipe_timeout_sec"`         // per pipe write / query round-trip (5); a write timeout = ET hung -> kill + relaunch
	PipeKeepAliveSec      int  `json:"pipe_keepalive_sec"`       // TCP keepalive on the pipe connections (15)
	HTTPHandlerTimeoutSec int  `json:"http_handler_timeout_sec"` // max time a normal HTTP handler may take before a 503 (10)
	LivenessStallSec      int  `json:"liveness_stall_sec"`       // a core loop silent this long -> goroutine dump + exit 3 (60)
	SkipEmpty             bool `json:"skip_empty"`

	LogFile  string `json:"log_file"`   // "" = console only, default "wolffiles-agent.log"
	LogMaxMB int    `json:"log_max_mb"` // rotate the log file at this size (20)
	LogKeep  int    `json:"log_keep"`   // rotated files kept: <log>.1 .. <log>.N (5)

	// --- alerts: Discord webhook ---------------------------------------------
	// Never on the hot path: alerts are queued and posted by their own
	// goroutine with a short HTTP timeout; a dead webhook only costs a log line.
	AlertWebhookURL   string `json:"alert_webhook_url"`   // Discord webhook URL; "" = alerts off
	AlertName         string `json:"alert_name"`          // shown in every alert; "" = host name
	AlertCooldownSec  int    `json:"alert_cooldown_sec"`  // the same alert at most once per this (300)
	AlertGraceSec     int    `json:"alert_grace_sec"`     // a state problem must last this long before it alerts (60)
	AlertDailySummary bool   `json:"alert_daily_summary"` // also post the midnight summary to the webhook

	// --- self-update from GitHub releases --------------------------------------
	UpdateMode       string `json:"update_mode"`        // "notify" (default): check + report; "auto": also install; "off"
	UpdateCheckHours int    `json:"update_check_hours"` // how often to check (6)

	// --- Twitch integration -------------------------------------------------
	// All inert unless twitch_enabled. A Twitch failure must NEVER disturb the
	// broadcast or block a server switch -- everything runs off the hot path and
	// only logs on error.
	TwitchEnabled       bool   `json:"twitch_enabled"`
	TwitchClientID      string `json:"twitch_client_id"`
	TwitchClientSecret  string `json:"twitch_client_secret"`
	TwitchRefreshToken  string `json:"twitch_refresh_token"`  // minted once (see README)
	TwitchBroadcasterID string `json:"twitch_broadcaster_id"` // resolved from the token if blank
	TwitchTitleTemplate string `json:"twitch_title_template"` // placeholders: {map} {server} {serverip} {mod} {players}
	// TwitchMarkersEnabled drops a stream marker when a replay airs.
	TwitchMarkersEnabled bool `json:"twitch_markers_enabled"`
	// TwitchMarkerHighlights additionally marks high-value highlights even
	// without a replay. Default off so markers don't flood the VOD.
	TwitchMarkerHighlights bool `json:"twitch_marker_highlights"`

	// system monitor: volume reported by /system; "" = auto (C:\ or /)
	DiskPath string `json:"disk_path"`

	// console lines sent via pipeline each time the client enters a map
	// (after "team s"), e.g. ["snd_restart"] to re-bind the audio device
	PostConnectExec []string `json:"post_connect_exec"`

	// audio monitoring via OBS volume meter events
	AudioInput      string `json:"audio_input"`       // OBS input to watch, e.g. "CABLE Output"; "" = off
	AudioSilenceSec int    `json:"audio_silence_sec"` // silence longer than this = problem (default 30)
	// expected Windows default playback device (substring match),
	// e.g. "CABLE Input"; "" = check disabled
	WinExpectDefault string `json:"win_expect_default"`
	// send snd_restart automatically when silence is detected (cooldown 5min)
	AudioAutoFix bool `json:"audio_autofix"`

	// --- rotation-time PK3 cleanup ---
	// On every server rotation (/switch, or the watchdog re-deploy), sweep the
	// shared homepath's mod dirs and dlcache to keep them from filling with
	// auto-downloaded pk3s. Off unless RotatePK3Clear is true.
	//
	// Sequencing is fixed: rotation triggers -> ET (and any warm replay
	// instance) is shut down so no file is locked -> per-folder rules apply
	// -> ET starts on the new server and re-downloads what it needs.
	//
	// Safety: etmain is NEVER touched, regardless of what appears in Rules.
	// Only *.pk3 directly inside the configured folder is considered; any path
	// containing ".." or a symlink escape out of RotatePK3Homepath is refused.
	RotatePK3Clear    bool          `json:"rotate_pk3_clear"`
	RotatePK3Homepath string        `json:"rotate_pk3_homepath"` // shared homepath; "" -> live_homepath
	RotatePK3Rules    []PK3RuleJSON `json:"rotate_pk3_rules"`
}

// PK3RuleJSON is one folder's cleanup policy as read from config.json.
// Mode: "whitelist" (keep listed, delete rest) or "blacklist" (delete listed,
// keep rest). List: the file basenames the rule refers to. An empty whitelist
// list means "clear the entire folder" (valid, powerful, and warned about).
type PK3RuleJSON struct {
	Folder string   `json:"folder"`
	Mode   string   `json:"mode"`
	List   []string `json:"list"`
}

var cfg Config

// defaultConfig is the template written when config.json is missing on
// Windows; defaultConfigLinux (below) is the Linux one. defaultConfigFor picks.
const defaultConfig = `{
  "listen": "0.0.0.0:8788",
  "token": "CHANGE_ME_MIN_32_RANDOM_CHARS",

  "et_path": "C:\\ETLegacy\\wolftv.exe",
  "et_exe_name": "wolftv.exe",
  "et_args": [
    "+set", "r_mode", "-1",
    "+set", "r_customwidth", "1920",
    "+set", "r_customheight", "1080",
    "+set", "r_fullscreen", "0",
    "+set", "com_maxfps", "125",
    "+set", "s_volume", "0.5",
    "+set", "name", "^7Wolf^1TV ^8Bot",
    "+set", "cl_wtvPort", "8790",
    "+set", "cl_wtvTitle", "WolfTV-1",
    "+set", "b_backupcvars", "0",
    "+set", "snaps", "40",
    "+set", "rate", "90000"
  ],

  "obs_path": "C:\\Program Files\\obs-studio\\bin\\64bit\\obs64.exe",
  "obs_addr": "127.0.0.1:4455",
  "obs_password": "",
  "obs_browser_input": "Wolffiles Overlay",
  "kill_obs_on_stop": false,

  "scene_live": "Live",
  "scene_replay": "Replay",
  "scene_standby": "Standby",

  "pipe_addr": "127.0.0.1:8790",

  "replay_enabled": false,
  "replay_pipe_addr": "127.0.0.1:8791",
  "replay_profile": "wolftv-replay",
  "replay_idle_stop_sec": 300,
  "replay_pre_sec": 8,
  "replay_post_sec": 5,
  "replay_speed": 0.4,
  "replay_seek_timescale": 8,
  "replay_title": "WolfTV-Replay",
  "live_homepath": "",
  "replay_demo_dir": "wtvdemos",
  "dry_run": false,

  "dir_min_sec": 120,
  "dir_max_sec": 300,
  "prefer_humans": true,
  "spec_delay_sec": 5,
  "post_connect_exec": [],

  "watch_name": "WolfTV Bot",
  "watch_interval_sec": 60,
  "watch_fail_limit": 3,
  "tele_timeout_sec": 30,
  "skip_empty": true,

  "audio_input": "CABLE Output",
  "audio_silence_sec": 30,
  "audio_autofix": true,
  "win_expect_default": "CABLE Input",

  "rotate_pk3_clear": false,
  "rotate_pk3_homepath": "",
  "rotate_pk3_rules": [],

  "disk_path": "",
  "log_file": "wolffiles-agent.log",

  "alert_webhook_url": "",
  "update_mode": "notify"
}
`

// defaultConfigLinux: same structure, Linux paths; no VB-CABLE / Windows
// default-device check (audio_input empty = silence monitor off until set to
// the OBS input carrying the stream audio, e.g. a PulseAudio/PipeWire monitor).
const defaultConfigLinux = `{
  "listen": "0.0.0.0:8788",
  "token": "CHANGE_ME_MIN_32_RANDOM_CHARS",

  "et_path": "/opt/etlegacy/wolftv",
  "et_exe_name": "wolftv",
  "et_args": [
    "+set", "fs_homepath", "/home/wolftv/.etlegacy",
    "+set", "r_fullscreen", "0",
    "+set", "com_maxfps", "125",
    "+set", "s_volume", "0.5",
    "+set", "name", "^7Wolf^1TV ^8Bot",
    "+set", "cl_wtvPort", "8790",
    "+set", "cl_wtvTitle", "WolfTV-1",
    "+set", "b_backupcvars", "0",
    "+set", "snaps", "40",
    "+set", "rate", "90000"
  ],
  "resolution": "1080p",

  "obs_path": "/usr/bin/obs",
  "obs_addr": "127.0.0.1:4455",
  "obs_password": "",
  "obs_browser_input": "Wolffiles Overlay",
  "kill_obs_on_stop": false,

  "scene_live": "Live",
  "scene_replay": "Replay",
  "scene_standby": "Standby",

  "pipe_addr": "127.0.0.1:8790",

  "replay_enabled": false,
  "replay_pipe_addr": "127.0.0.1:8791",
  "replay_profile": "wolftv-replay",
  "live_homepath": "",
  "replay_demo_dir": "wtvdemos",

  "dir_min_sec": 120,
  "dir_max_sec": 300,
  "prefer_humans": true,
  "spec_delay_sec": 5,
  "post_connect_exec": [],

  "watch_name": "WolfTV Bot",
  "watch_interval_sec": 60,
  "watch_fail_limit": 3,
  "tele_timeout_sec": 30,
  "skip_empty": true,

  "audio_input": "",
  "audio_silence_sec": 30,
  "audio_autofix": false,
  "win_expect_default": "",

  "rotate_pk3_clear": false,
  "rotate_pk3_homepath": "",
  "rotate_pk3_rules": [],

  "disk_path": "",
  "log_file": "wolffiles-agent.log",

  "alert_webhook_url": "",
  "update_mode": "notify"
}
`

// defaultConfigFor returns the config template for an OS.
func defaultConfigFor(goos string) string {
	if goos == "windows" {
		return defaultConfig
	}
	return defaultConfigLinux
}

// configPath is where config.json was read from; director.json (the runtime,
// panel-editable director settings) is written next to it.
var configPath = "config.json"

// cliDryRun records the -dry-run CLI flag so it survives a /reload (which
// re-reads the file's dry_run but must not lose the command-line override).
var cliDryRun bool

// cfgMu serialises /reload writers. Readers across the agent access cfg
// lock-free by existing design; /reload only mutates the hot-reloadable fields
// (see reload.go), whose torn-read window is microseconds and self-correcting.
var cfgMu sync.Mutex

func loadConfig() {
	path := "config.json"
	for _, a := range os.Args[1:] {
		if a == "-dry-run" || a == "--dry-run" {
			cliDryRun = true
			continue
		}
		path = a // first non-flag argument is the config path
	}
	configPath = path
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if werr := os.WriteFile(path, []byte(defaultConfigFor(runtime.GOOS)), 0644); werr != nil {
			log.Fatalf("config: %s fehlt und konnte nicht angelegt werden: %v", path, werr)
		}
		log.Printf("config: %s fehlte -- eine Vorlage wurde erstellt.", path)
		log.Printf("config: Bitte bearbeiten (mindestens: token, et_path, obs_password) und den Agent neu starten.")
		os.Exit(1)
	}
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	c, perr := parseConfigBytes(data, true) // true: log deprecation warnings at startup
	if perr != nil {
		log.Fatalf("config: %v", perr)
	}
	cfg = c
}

// parseConfigBytes unmarshals, validates and fills defaults for a config, WITHOUT
// touching the running cfg or exiting -- so it is reusable by /reload. warn logs
// one-time deprecation notices (startup only). Returns an error the caller can
// surface instead of dying half-configured.
func parseConfigBytes(data []byte, warn bool) (Config, error) {
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, fmt.Errorf("parse: %w", err)
	}
	if len(c.Token) < 16 {
		return Config{}, errStr("token missing or too short")
	}
	applyDefaults(&c, warn)
	return c, nil
}

// applyDefaults fills in the same defaults loadConfig always applied. Operates
// on a pointer so it is shared by startup and reload.
func applyDefaults(c *Config, warn bool) {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	c.Game = normGame(c.Game)
	if c.EtExeName == "" {
		c.EtExeName = "wolftv.exe"
	}
	if c.ObsAddr == "" {
		c.ObsAddr = "localhost:4455"
	}
	if c.Listen == "" {
		c.Listen = "0.0.0.0:8788"
	}
	// Live is the scene we always cut back to, so it needs a sane default.
	// Replay/Standby stay empty if unset -- /scene then reports them as
	// unconfigured instead of switching to a scene that doesn't exist.
	if c.SceneLive == "" {
		c.SceneLive = "Live"
	}
	def(&c.DirMinSec, 120)
	def(&c.DirMaxSec, 300)
	def(&c.SpecDelaySec, 5)
	def(&c.WatchIntervalSec, 60)
	def(&c.WatchFailLimit, 3)
	def(&c.TeleTimeoutSec, 30)
	def(&c.PipeTimeoutSec, 5)
	def(&c.PipeKeepAliveSec, 15)
	def(&c.HTTPHandlerTimeoutSec, 10)
	def(&c.LivenessStallSec, 60)
	def(&c.LogMaxMB, 20)
	def(&c.LogKeep, 5)
	def(&c.AlertCooldownSec, 300)
	def(&c.AlertGraceSec, 60)
	def(&c.UpdateCheckHours, 6)
	switch c.UpdateMode {
	case "notify", "auto", "off":
	case "":
		c.UpdateMode = "notify"
	default:
		if warn {
			log.Printf("config: update_mode %q unknown (notify|auto|off) -- using notify", c.UpdateMode)
		}
		c.UpdateMode = "notify"
	}
	if c.LogFile == "" {
		c.LogFile = "wolffiles-agent.log"
	}
	def(&c.AudioSilenceSec, 30)
	if c.DirMaxSec < c.DirMinSec {
		c.DirMaxSec = c.DirMinSec
	}

	// --- replay defaults ---
	if cliDryRun {
		c.DryRun = true
	}
	def(&c.ReplayIdleStopSec, 300)
	def(&c.ReplayPreSec, 8)
	def(&c.ReplayPostSec, 5)
	def(&c.ReplaySeekTimescale, 8)
	if c.ReplaySpeed <= 0 {
		c.ReplaySpeed = 0.4
	}
	if c.ReplayTitle == "" {
		c.ReplayTitle = "WolfTV-Replay"
	}
	if c.ReplaySeekMode != "fastforward" {
		c.ReplaySeekMode = "timescale" // default to the known-working seek
	}
	if c.ReplayProfile == "" {
		c.ReplayProfile = "wolftv-replay"
	}
	if c.ReplayDemoDir == "" {
		c.ReplayDemoDir = "wtvdemos"
	}
	// Auto-detect the live homepath from et_args unless set. The replay
	// instance runs under this same homepath -- it is the only place the pk3s
	// the demos need exist.
	if c.LiveHomepath == "" {
		c.LiveHomepath = argValue(c.EtArgs, "fs_homepath")
	}
	if c.ReplayHomepath != "" && c.ReplayHomepath != c.LiveHomepath && warn {
		log.Printf("config: replay_homepath (%s) is obsolete and IGNORED -- the replay instance "+
			"runs under the live homepath (%s), otherwise it has none of the pk3s the demos need",
			c.ReplayHomepath, c.LiveHomepath)
	}
	c.ReplayHomepath = ""
	if c.FsGame != "" {
		if warn {
			log.Printf("config: fs_game (%s) is obsolete and IGNORED -- demos live in one flat "+
				"directory and each segment reports the mod that recorded it", c.FsGame)
		}
		c.FsGame = ""
	}
}

// argValue returns the value following `+set <key>` (or a bare `<key>`) in an
// ET argument list, or "" if absent. Used to recover fs_homepath / fs_game.
func argValue(args []string, key string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == key || args[i] == "+set" && i+2 < len(args) && args[i+1] == key {
			if args[i] == key {
				return args[i+1]
			}
			return args[i+2]
		}
	}
	return ""
}
