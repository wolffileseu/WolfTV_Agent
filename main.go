package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// instance is one managed ET process with its own pipeline, telemetry and
// (for the live instance) director/watchdog/audio state. The agent runs one
// or two of these: the always-on "live" streaming instance and an optional
// on-demand "replay" instance. They share NO mutable state, so a replay
// failure can never disturb the live broadcast.
type instance struct {
	name       string // "live" | "replay" (logs only)
	homepath   string // fs_homepath; the replay instance shares the live one
	pipeAddr   string // this instance's cl_wtvPort pipe address
	directs    bool   // run the auto-director against this instance
	feedEvents bool   // feed this instance's actions/demos into the event feed

	// pendingConnect: console line sent once the client's pipe says hello.
	// A password-protected server is joined that way instead of with
	// "+password <pw>" on the command line, which every local user can read
	// in the process list.
	pendingConnect string

	mu    sync.Mutex
	etCmd *exec.Cmd
	// fsGame is the mod this process was LAUNCHED with. For the replay
	// instance it decides whether a warm process can play the next demo:
	// a demo is only playable by the mod that recorded it. "" = not running.
	fsGame        string
	desired       bool
	servers       []string
	password      string
	overlayURL    string
	currentServer string
	startedAt     time.Time
	nameFails     int

	// adopted: this instance's ET was already running when the agent started
	// (e.g. across a /restart) and is managed through the control pipe rather
	// than a child-process handle. Set by adoptLiveET, cleared by spawn. An
	// adopted instance is still fully watched (it just judges liveness by the
	// pipe, not a child handle) -- see the watchdog.
	adopted bool
	// restartDeadline bounds the ONE hands-off window: the brief grace after
	// adopting an ET while its pipe reattaches. Zero except during that window.
	restartDeadline time.Time

	// pipeline
	pipe          *pipeConn
	pipeUp        bool
	lastEvent     time.Time
	tele          Telemetry
	discSince     time.Time
	etDone        chan struct{}
	pipeCaps      map[string]bool
	clientVersion string
	// vidRestarted: the replay instance gets one vid_restart after its first
	// hello so its resolution does not depend on what its (possibly empty, fresh)
	// profile config contains. Reset on every (re)spawn.
	vidRestarted bool

	// stopPipe, when closed, makes pipeLoop return (tests only; nil = forever)
	stopPipe chan struct{}

	// hang detection (see pipeConn): how often this client was found hung
	hungCount      int
	lastHungAt     time.Time
	lastHungReason string

	// audio monitor
	audioMonUp    bool
	audioLevel    float64
	audioLastLoud time.Time
	winDefaultOut string
	freeSince     time.Time
	angleFails    int    // camera angle: drops right after joining in a row (back-off)
	angleServer   string // the server angleFails counts for
	manualUntil   time.Time
	lastAudioFix  time.Time
	pending       map[int]chan playersReply
	// live only: the last players reply had slots_reliable false
	slotsUnreliable bool
	// live only: teams seen speclocked on this map (1 = axis, 2 = allies)
	speclockSeen int
	// live director: the last pick was sent as follow "<name>" (slots
	// unreliable), so curTargetSlot is -1 but a target is set
	followByName bool
	reqID        int

	// director
	specSent      bool
	activeSince   time.Time
	nextSwitch    time.Time
	lastSwitch    time.Time // when the camera last actually changed target (spike cadence)
	curTarget     string
	curTargetSlot int
}

// st is the LIVE instance. Existing call sites use it exactly as before; the
// only change is that it is now a pointer to an instance value.
var st = &instance{name: "live", directs: true, feedEvents: true}

// rp is the optional REPLAY instance (nil unless replay_enabled).
var rp *instance

/* ---------------- http ---------------- */

func auth(w http.ResponseWriter, r *http.Request) bool {
	got := []byte(r.Header.Get("Authorization"))
	want := []byte("Bearer " + cfg.Token)
	if cfg.Token == "" || subtle.ConstantTimeCompare(got, want) != 1 {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type startReq struct {
	Servers    []string `json:"servers"`
	Password   string   `json:"password"`
	OverlayURL string   `json:"overlay_url"`
}

func parseStartReq(w http.ResponseWriter, r *http.Request) (*startReq, bool) {
	var req startReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || len(req.Servers) == 0 {
		writeJSON(w, 400, map[string]string{"error": `body must be {"servers":["ip:port",...]}`})
		return nil, false
	}
	if err := validServerPassword(req.Password); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return nil, false
	}
	return &req, true
}

// validServerPassword: a game server password goes into the client console
// (password "<pw>"; connect ...), so it must not be able to end the quoted
// value or the command.
func validServerPassword(pw string) error {
	if len(pw) > 64 {
		return fmt.Errorf("password: at most 64 characters")
	}
	for _, r := range pw {
		if r < 0x20 || r > 0x7e || r == '"' || r == ';' || r == '\\' {
			return fmt.Errorf(`password: printable ASCII without " ; or \`)
		}
	}
	return nil
}

// connectLine is the console line that joins server, with its password.
// The password is always set (also to ""), so a password of the previous
// server is not sent to the next one.
func connectLine(server, password string) string {
	return "password \"" + password + "\";connect " + server
}

func handleStart(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	req, ok := parseStartReq(w, r)
	if !ok {
		return
	}
	// A manual /start always begins from a clean slate: a running live ET
	// (spawned or adopted), the replay ET and any stray ET are ended first.
	// (Rotation and the panel's tick use /switch, which reuses a running ET.)
	st.mu.Lock()
	running := st.runningLocked()
	st.mu.Unlock()
	if running || len(pidsByName(cfg.EtExeName)) > 0 {
		log.Println("start: ET already running -- manual start: ending all ET processes for a clean start")
		stopAllET()
	}
	// deploy probes servers over the network: never under st.mu.
	target, err := deploy(req.Servers, req.Password, req.OverlayURL)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	st.mu.Lock()
	st.desired = true
	st.mu.Unlock()
	kickOBSStatus()

	// pre-flight: is the right playback device the Windows default?
	if cfg.WinExpectDefault != "" {
		if name := winDefaultPlayback(); !winDeviceOK(name) {
			log.Printf("start: WARNING default playback is %q, expected %q -- stream may be SILENT",
				name, cfg.WinExpectDefault)
		}
		st.mu.Lock()
		st.winDefaultOut = winDefaultPlayback()
		st.mu.Unlock()
	}

	if !obsOn() {
		if ffmpegStreamOn() {
			ffmpegStreamStart()
			log.Println("started on", target, "-- streaming with ffmpeg to", maskStreamURL(cfg.StreamURL))
			writeJSON(w, 200, map[string]any{"ok": true, "server": target, "streaming": true, "note": "no OBS: streaming with ffmpeg"})
			return
		}
		log.Println("started on", target, "-- OBS disabled, ET only (no stream)")
		writeJSON(w, 200, map[string]any{"ok": true, "server": target, "streaming": false, "note": "obs_enabled is false and no stream_url: ET only, no stream"})
		return
	}

	time.Sleep(8 * time.Second) // let ET create its window

	obs, err := ensureOBS()
	if err != nil {
		log.Println("start: obs error:", err)
		writeJSON(w, 500, map[string]string{"error": "obs: " + err.Error(), "server": target,
			"note": "ET running, stream NOT started"})
		return
	}
	defer obs.Disconnect()
	var serr error
	for i := 0; i < 10; i++ {
		_, serr = obs.Stream.StartStream()
		if serr == nil ||
			strings.Contains(strings.ToLower(serr.Error()), "already") ||
			strings.Contains(strings.ToLower(serr.Error()), "outputrunning") {
			serr = nil
			break
		}
		log.Println("start: stream not ready, retrying:", serr)
		time.Sleep(3 * time.Second)
	}
	if serr != nil {
		log.Println("start: stream error:", serr)
		writeJSON(w, 500, map[string]string{"error": "stream start: " + serr.Error(), "server": target})
		return
	}
	setOverlayURL(req.OverlayURL)
	log.Println("started, streaming on", target)
	writeJSON(w, 200, map[string]any{"ok": true, "server": target, "streaming": true})
}

func handleSwitch(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	req, ok := parseStartReq(w, r)
	if !ok {
		return
	}
	target, err := deploy(req.Servers, req.Password, req.OverlayURL)
	if err == nil {
		st.mu.Lock()
		st.desired = true
		st.mu.Unlock()
	}
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	log.Println("switched to", target)
	writeJSON(w, 200, map[string]any{"ok": true, "server": target})
}

// handleExec: raw console command passthrough (debug / future features).
func handleExec(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	var req struct {
		Line string `json:"line"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Line == "" {
		writeJSON(w, 400, map[string]string{"error": `body must be {"line":"..."}`})
		return
	}
	st.mu.Lock()
	ok := st.pipeExecLocked(req.Line)
	st.mu.Unlock()
	if !ok {
		writeJSON(w, 503, map[string]string{"error": "pipeline not connected"})
		return
	}
	log.Println("exec:", maskSecrets(req.Line))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func handleStop(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if cfg.KillObsOnStop && obsOn() {
		// platform_windows.go / platform_linux.go pick taskkill vs pkill.
		// External command: never under st.mu.
		killOwnOBS()
	}
	lateAdoptCancel.Store(true) // a late look for the live ET (after an update) ends here
	deployMu.Lock()             // no deploy may respawn ET while we take it down
	st.mu.Lock()
	unmanaged := !st.runningLocked() // a live ET we never took over
	st.desired = false
	st.kill()
	st.currentServer = ""
	st.mu.Unlock()
	ang.Lock()
	ang.sceneDirty = false
	ang.Unlock()
	if unmanaged && cfg.PipeAddr != "" {
		// a live ET the agent never took over (pipe answered late after an
		// update) would keep streaming: stop means stop
		killPipeOwner(cfg.PipeAddr, "live")
	}
	deployMu.Unlock()

	// abort any in-flight replay so it does not linger against a stopped broadcast
	if rp != nil {
		replay.stop()
	}
	ffmpegStreamStop()

	if obs, err := obsClient(); err == nil {
		_, _ = obs.Stream.StopStream()
		obs.Disconnect()
		log.Println("stream stopped")
	}
	kickOBSStatus()
	log.Println("stopped")
	writeJSON(w, 200, map[string]any{"ok": true})
}

// statusLockWait bounds how long /status waits for st.mu. Nothing may hold
// st.mu across I/O any more, but /status must answer in well under 100 ms even
// if something does: it then serves the last snapshot, flagged stale.
const statusLockWait = 50 * time.Millisecond

var statusCache struct {
	sync.Mutex
	resp map[string]any
	at   time.Time
}

// liveStatus builds the instance part of /status from st (fresh=true) or, if
// st.mu is not available within statusLockWait, from the last snapshot.
func liveStatus() (map[string]any, bool) {
	if !lockWithin(&st.mu, statusLockWait) {
		statusCache.Lock()
		resp := make(map[string]any, len(statusCache.resp)+2)
		for k, v := range statusCache.resp {
			resp[k] = v
		}
		at := statusCache.at
		statusCache.Unlock()
		resp["agent_version"] = version
		resp["stale"] = true
		if !at.IsZero() {
			resp["stale_sec"] = int(time.Since(at).Seconds())
		}
		return resp, false
	}
	resp := map[string]any{
		// an adopted ET has no child handle but is genuinely running.
		"et_running":     st.etCmd != nil || st.adopted,
		"adopted":        st.adopted,
		"agent_version":  version,
		"game":           cfg.Game,
		"server":         st.currentServer,
		"watchdog":       st.desired,
		"pipeline":       st.pipeUp,
		"telemetry":      st.tele,
		"following":      st.curTarget,
		"client_version": st.clientVersion,
		"audio": map[string]any{
			"monitor":    st.audioMonUp,
			"level":      st.audioLevel,
			"db":         audioDB(st.audioLevel),
			"silent_sec": int(time.Since(st.audioLastLoud).Seconds()),
			"ok": st.audioMonUp && !st.audioLastLoud.IsZero() &&
				time.Since(st.audioLastLoud) < time.Duration(cfg.AudioSilenceSec)*time.Second,
			"default_device": st.winDefaultOut,
			"device_ok":      cfg.WinExpectDefault == "" || winDeviceOK(st.winDefaultOut),
		},
		"pipe_hung_count": st.hungCount,
		"angles":          anglesBrief(), // camera angles: count, on air, picture in picture
		"on_air_slot":     liveFollowSlot(st.tele, st.curTarget, st.curTargetSlot),
	}
	if st.etCmd != nil {
		resp["uptime_sec"] = int(time.Since(st.startedAt).Seconds())
	}
	if !st.lastHungAt.IsZero() {
		resp["last_hung"] = map[string]any{
			"time":   st.lastHungAt.Format(time.RFC3339),
			"reason": st.lastHungReason,
		}
	}
	st.mu.Unlock()
	statusCache.Lock()
	statusCache.resp = resp
	statusCache.at = time.Now()
	statusCache.Unlock()
	return resp, true
}

// handleStatus never waits on the pipeline or OBS: instance state comes from a
// lock-bounded snapshot, OBS state from the background poller (obs.go).
func handleStatus(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	live, _ := liveStatus()
	resp := make(map[string]any, len(live)+6)
	for k, v := range live {
		resp[k] = v
	}
	// a camera angle on air: "following" is its player, not the live camera's
	if k := angleProgram(); k > 1 && anglesCount() > 1 {
		if a := angleInst(k); a != nil && lockWithin(&a.mu, statusLockWait) {
			t := a.tele
			a.mu.Unlock()
			resp["following"] = followingName(t, false, "", -1)
			resp["on_air_slot"] = liveFollowSlot(t, "", -1)
		}
	}
	// not during a replay: its player is not the live camera's
	if slot, ok := resp["on_air_slot"].(int); ok && !replay.onAir() {
		if p := onAirPlayer(slot); p != nil {
			resp["on_air"] = p
		}
	}
	obsUp, streaming, checked := cachedOBSStatus()
	resp["obs_up"] = obsUp
	resp["obs_enabled"] = obsOn()
	resp["streaming"] = streaming
	if ffmpegStreamOn() {
		resp["streaming"] = ffmpegStreaming()
		resp["stream"] = ffmpegStatus()
	}
	if !checked.IsZero() {
		resp["obs_checked_sec"] = int(time.Since(checked).Seconds())
	}
	ages := hb.ages(time.Now())
	lv := make(map[string]int, len(ages))
	for k, a := range ages {
		lv[k] = int(a.Seconds())
	}
	resp["liveness"] = lv
	resp["console_dropped_lines"] = console.droppedTotal()
	resp["update"] = updateStatus()
	resp["alerts"] = map[string]any{"enabled": cfg.AlertWebhookURL != "", "counters": alerts.counters(), "events_today": stats.snapshot()}
	if lc := getLastCrash(); lc != nil {
		resp["last_crash"] = map[string]any{
			"time":          lc.Time.Format(time.RFC3339),
			"subsystem":     lc.Subsystem,
			"summary":       lc.Summary,
			"report_file":   lc.ReportFile,
			"restart_count": lc.RestartCount,
		}
	}
	writeJSON(w, 200, resp)
}

func handleLog(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	lines := 200
	if s := r.URL.Query().Get("lines"); s != "" {
		n := 0
		ok := true
		for _, c := range s {
			if c < '0' || c > '9' {
				ok = false
				break
			}
			n = n*10 + int(c-'0')
		}
		if ok && n > 0 && n <= 2000 {
			lines = n
		}
	}
	data, err := os.ReadFile(cfg.LogFile)
	if err != nil {
		writeJSON(w, 200, map[string]any{"log": "", "error": "no log file"})
		return
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	writeJSON(w, 200, map[string]any{"log": strings.Join(all, "\n")})
}

// /players is served from a cache refreshed in the background: the handler
// never waits on a pipeline round-trip or a getstatus probe.
var plCache struct {
	sync.Mutex
	players    []pipePlayer
	unreliable bool // the client's slots_reliable was false
	pings      map[string]int
	server     string
	at         time.Time
	refreshing bool
}

const (
	playersRefreshAfter = 2 * time.Second  // older than this -> refresh in the background
	playersMaxAge       = 30 * time.Second // older than this -> report unavailable
)

func refreshPlayersCache() {
	defer func() {
		plCache.Lock()
		plCache.refreshing = false
		plCache.Unlock()
	}()
	players, reliable, ok := queryPlayersSlots(pipeTimeout())
	if !ok {
		return // keep the last good list; it ages out after playersMaxAge
	}
	st.mu.Lock()
	server := st.currentServer
	st.mu.Unlock()
	// enrich with ping/bot info from getstatus (best effort, UDP, bounded)
	pings := map[string]int{}
	if sp, alive := q3GetStatus(server); alive {
		for _, p := range sp {
			pings[strings.ToLower(cleanName(p.Name))] = p.Ping
		}
	}
	plCache.Lock()
	plCache.players, plCache.pings, plCache.server, plCache.at = players, pings, server, time.Now()
	plCache.unreliable = !reliable
	plCache.Unlock()
}

func handlePlayers(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	plCache.Lock()
	players, pings, server, at := plCache.players, plCache.pings, plCache.server, plCache.at
	unreliable := plCache.unreliable
	if time.Since(at) > playersRefreshAfter && !plCache.refreshing {
		plCache.refreshing = true
		goGuarded("players-refresh", refreshPlayersCache)
	}
	plCache.Unlock()
	if at.IsZero() || time.Since(at) > playersMaxAge {
		writeJSON(w, 503, map[string]any{"error": "client query unavailable", "players": []any{}})
		return
	}
	curSlot := -1
	if lockWithin(&st.mu, statusLockWait) {
		curSlot = st.curTargetSlot
		st.mu.Unlock()
	}
	out := make([]map[string]any, 0, len(players))
	for _, p := range players {
		ping, hasPing := pings[strings.ToLower(cleanName(p.Name))]
		team := teamName(p.Team)
		out = append(out, map[string]any{
			"slot":       p.Slot,
			"name":       p.Name,
			"name_clean": cleanName(p.Name),
			"team":       team,
			"ping":       ping,
			"bot":        p.Bot || hasPing && ping == 0,
			"current":    p.Slot == curSlot,
		})
	}
	writeJSON(w, 200, map[string]any{"players": out, "server": server,
		"age_ms": time.Since(at).Milliseconds(), "slots_reliable": !unreliable})
}

func handleFollow(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	var req struct {
		Slot *int `json:"slot"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Slot == nil {
		writeJSON(w, 400, map[string]string{"error": `body must be {"slot":N}`})
		return
	}
	// slots_reliable false: the slot may be another player's -- follow the
	// name the panel saw at that slot instead
	byName := ""
	plCache.Lock()
	if plCache.unreliable {
		for _, p := range plCache.players {
			if p.Slot == *req.Slot {
				byName = strings.ReplaceAll(p.Name, `"`, "")
			}
		}
	}
	plCache.Unlock()
	st.mu.Lock()
	ok := st.pipeUp
	switch {
	case byName != "":
		ok = programExecLocked(`follow "` + byName + `"`)
	case anglesCount() > 1:
		cameraFollowLocked(*req.Slot, "panel") // hard cut when an angle is on that player
	default:
		ok = st.pipeExecLocked(fmt.Sprintf("follow %d", *req.Slot))
	}
	if ok {
		st.curTargetSlot = *req.Slot
		// hold this pick for one director cycle; also protects it from the
		// free-cam healer during that window (player death/respawn)
		hold := time.Now().Add(time.Duration(cfg.DirMinSec) * time.Second)
		st.nextSwitch = hold
		st.manualUntil = hold
		st.freeSince = time.Time{}
	}
	st.mu.Unlock()
	if !ok {
		writeJSON(w, 503, map[string]string{"error": "pipeline not connected"})
		return
	}
	log.Printf("manual follow slot %d (via panel)", *req.Slot)
	writeJSON(w, 200, map[string]any{"ok": true, "slot": *req.Slot})
}

func handleEvents(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	var since int64
	if s := r.URL.Query().Get("since"); s != "" {
		ok := true
		var n int64
		for _, c := range s {
			if c < '0' || c > '9' {
				ok = false
				break
			}
			n = n*10 + int64(c-'0')
		}
		if ok {
			since = n
		}
	}
	evs, hl, seg, scans, cur := feed.snapshot(since)
	writeJSON(w, 200, map[string]any{
		"seq":        cur,
		"events":     evs,
		"highlights": hl,
		"segments":   seg,
		"scans":      scans,
	})
}

func main() {
	// Handled before loadConfig so `wolftv-agent -version` works on a fresh
	// box that has no config.json yet.
	if detectVersionFlag(os.Args[1:]) {
		fmt.Println(version)
		os.Exit(0)
	}
	// `wolftv-agent setup`: install everything for a headless Linux box.
	if len(os.Args) > 1 && os.Args[1] == "setup" {
		os.Exit(runSetup(os.Args[2:]))
	}
	// Backstop for a panic on the main goroutine itself (config parse, HTTP
	// serve). recover() cannot catch fatal runtime errors ("concurrent map
	// writes", OOM) or os.Exit -- for those the stderr redirect from the
	// autostart config is the last line of defence (see README).
	defer func() {
		if r := recover(); r != nil {
			handleCrash("main", r, debug.Stack())
		}
	}()
	// First thing: a click into the console window must not be able to freeze
	// the agent (Windows QuickEdit). Logged once the log sink is up.
	quickEditOff, quickEditErr := disableQuickEdit()
	loadConfig()
	loadStreamSettings()
	loadStreamTarget()
	applyStreamOverlay(&cfg) // panel's stream.json over config.json
	loadDirectorConfig()
	// Log file first and synchronously (always complete); console through a
	// non-blocking queue (a stuck console only drops console lines).
	editor = newLineEditor(os.Stdout)
	console = newAsyncConsole(editor)
	sink := logSink{console: console}
	var logOpenErr error
	if cfg.LogFile != "" {
		if f, err := openRotating(cfg.LogFile, int64(cfg.LogMaxMB)<<20, cfg.LogKeep); err == nil {
			sink.file = f
		} else {
			logOpenErr = err
		}
	}
	log.SetOutput(sink)
	if logOpenErr != nil {
		log.Println("log: cannot open", cfg.LogFile, logOpenErr)
	}
	consoleOut = console // command answers go through the non-blocking console
	switch {
	case quickEditErr != nil:
		log.Println("console: could not disable QuickEdit:", quickEditErr)
	case quickEditOff:
		log.Println("console: QuickEdit disabled -- clicking the window can no longer freeze the agent")
	}
	prevRun := startRunLog()                       // agent-run.json + crash-fatal.log: how the previous run ended
	st.pipeAddr = cfg.PipeAddr                     // the live instance uses the existing pipe_addr
	waitForPredecessor(cfg.Listen, 10*time.Second) // after a restart: let the old process let go of ET's pipe first
	adoptOrRestartLiveET()                         // re-attach to a healthy live ET, or kill a hung one
	goGuarded("pipeline-live", st.pipeLoop)
	goGuarded("director", directorLoop)
	goGuarded("watchdog", watchdog)
	goGuarded("audio-monitor", audioMonitor)
	goGuarded("win-audio-monitor", winAudioMonitor)
	goGuarded("crash-loop-monitor", crashLoopMonitor)
	goGuarded("obs-status", obsStatusLoop) // /status serves OBS state from this cache
	goGuarded("liveness", livenessMonitor) // core loop stalled > liveness_stall_sec -> dump + exit
	startSysMonitor(cfg.DiskPath)
	startGPUMonitor()                            // nvidia-smi sampler; silently inert without an NVIDIA card
	setupReplay()                                // second (replay) instance + goroutines; no-op unless enabled
	setupAngles()                                // camera angles (angles.json); one camera unless set
	goGuarded("auto-director", autoDirectorLoop) // auto-replay director; inert unless auto_replay enabled
	loadClips()
	goGuarded("twitch-viewers", viewerLoop) // no-op while Twitch is not connected
	setupTwitch()                           // title + markers; no-op unless twitch_enabled
	setupChat()                             // chat bridge (chat.json); off until enabled by the panel
	goGuarded("hw-detect", func() {         // GPUs + usable encoders (test encodes take a few seconds)
		h := detectHW(false)
		enc, _, note := currentEncoder()
		_, why := gpuRenderPrefix()
		log.Printf("stream: %d GPU(s) %s, encoders %v -> using %s%s; rendering: %s", len(h.GPUs), gpuNames(h), h.Encoders, enc, map[bool]string{true: " (" + note + ")"}[note != ""], why)
	})
	setupFFmpegStream() // no OBS + stream_url: ffmpeg streams the ET screen
	// Every route has a hard deadline: a stuck handler answers 503 instead of
	// holding the client (overlay.php, the panel) forever. /start, /switch and
	// /stop legitimately take long (ET launch, OBS start, server probes).
	fast := time.Duration(cfg.HTTPHandlerTimeoutSec) * time.Second
	route := func(path string, h http.HandlerFunc, d time.Duration) {
		http.Handle(path, http.TimeoutHandler(h, d, `{"error":"handler timeout"}`))
	}
	route("/start", handleStart, slowHandlerTimeout)
	route("/switch", handleSwitch, slowHandlerTimeout)
	route("/exec", handleExec, fast)
	route("/flag", handleFlag, fast) // the game's team flags (overlay name bar)
	route("/stop", handleStop, slowHandlerTimeout)
	route("/status", handleStatus, fast)
	route("/events", handleEvents, fast)
	route("/players", handlePlayers, fast)
	route("/scene", handleScene, fast)
	route("/follow", handleFollow, fast)
	route("/log", handleLog, fast)
	route("/system", handleSystem, fast)
	route("/replay", handleReplay, fast)
	route("/preview", handlePreview, fast)
	route("/stream/target", handleStreamTarget, fast)
	route("/replay/segments", handleReplaySegments, fast)
	route("/replay/stop", handleReplayStop, fast)
	route("/replay/status", handleReplayStatus, fast)
	route("/reload", handleReload, fast)
	route("/restart", handleRestart, fast)
	route("/backup", handleBackup, fast)
	route("/angles", handleAngles, fast)
	route("/angles/config", handleAnglesConfig, fast)
	route("/backup/restore", handleBackupRestore, fast)
	route("/director/config", handleDirectorConfig, fast)
	route("/director/status", handleDirectorStatus, fast)
	route("/twitch/status", handleTwitchStatus, fast)
	route("/twitch/clips", handleTwitchClips, fast)
	route("/vote", handleVote, fast)
	route("/vote/cast", handleVoteCast, fast)
	route("/vote/end", handleVoteEnd, fast)
	route("/twitch/auth/url", handleTwitchAuthURL, fast)
	route("/twitch/auth/app", handleTwitchAuthApp, fast)
	route("/twitch/auth", handleTwitchAuth, slowHandlerTimeout)
	route("/chat", handleChat, fast)
	route("/chat/say", handleChatSay, fast)
	route("/chat/config", handleChatConfig, fast)
	route("/stream/config", handleStreamConfig, fast)
	route("/stream/hw", handleStreamHW, slowHandlerTimeout)
	route("/update", handleUpdate, fast)
	route("/alerts/test", handleAlertTest, slowHandlerTimeout)
	route("/update/install", handleUpdateInstall, slowHandlerTimeout)
	log.Println(startupBanner(cfg.Listen))
	goGuarded("console-title", titleLoop) // live status in the window title
	goGuarded("health-alerts", healthAlertLoop)
	goGuarded("daily-summary", dailySummaryLoop)
	goGuarded("update-check", updateLoop)
	goGuarded("update-cleanup", cleanupOldBinary)
	startMsg := "agent " + version + " started"
	if r := os.Getenv("WTV_RESTART_REASON"); r != "" {
		startMsg += " (" + r + ")"
		os.Unsetenv("WTV_RESTART_REASON")
	}
	alertEvent("start", startMsg)
	if prevRun != "" {
		log.Println("runlog:", prevRun)
		if !strings.Contains(prevRun, "ended normally") {
			alertEvent("agent-exit", prevRun)
		}
	}
	goGuarded("console-icon", setConsoleIcon) // WolfTV icon on the console window (Windows; silent)
	watchExitSignals()                        // records why the agent was stopped
	if consoleInteractive() {
		log.Println("console: type 'help' and press Enter for commands (Up/Down = history)")
		startConsoleInput()
	}
	// serveWithRetry (not ListenAndServe) so a /restart handoff can rebind the
	// port once the previous process releases it.
	err := serveWithRetry(cfg.Listen, nil)
	log.Println("http: server stopped:", err)
	markExit(fmt.Sprintf("http server stopped: %v", err))
	console.flush(2 * time.Second)
	restoreConsoleBounded()
	os.Exit(1)
}
