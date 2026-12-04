package main

// Interactive commands in the agent's console window, plus a live status line
// in the window title.
//
// Typing never blocks the agent: stdin is read by its own goroutine, every
// command runs on a fresh goroutine and goes through the very same HTTP
// handlers the panel uses (called in-process, so behaviour, validation and
// logging are identical). Answers go to the non-blocking console; each command
// is also written to the log file so there is an audit trail.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// consoleHelp is printed by "help".
const consoleHelp = `Commands (type and press Enter):
  status                     broadcast, pipeline, OBS, audio, health
  players                    roster of the current server
  follow <slot>              point the camera at a player slot
  exec <console command>     send a command to the live ET (e.g. exec snd_restart)
  scene live|replay|standby  switch the OBS scene
  switch <ip:port> [...]     switch server (first reachable wins)
  start <ip:port> [...]      launch ET and start streaming
  stop yes                   stop ET and the stream
  replay stop                abort a running replay, back to live
  reload                     re-read config.json
  restart                    restart the agent (ET keeps running)
  log [n]                    last n log lines (default 20)
  update                     check GitHub for a newer release
  update install             download, verify and install it (ET keeps running)
  alert test                 send a test message to the alert webhook
  twitch login               connect Twitch: opens the browser, no restart needed
  version                    agent version
  help                       this list`

// consoleOut is where command answers go (the non-blocking console; tests
// replace it).
var consoleOut io.Writer = os.Stdout

// consoleInputLoop reads commands from stdin until EOF (no console attached,
// e.g. a Linux service with stdin=/dev/null, ends it immediately).
func consoleInputLoop(in io.Reader) {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		log.Printf("console: > %s", maskSecrets(line))
		goGuarded("console-cmd", func() { runConsoleCommand(line, consoleOut) })
	}
}

// runConsoleCommand executes one command line and writes the answer to out.
func runConsoleCommand(line string, out io.Writer) {
	f := strings.Fields(line)
	if len(f) == 0 {
		return
	}
	cmd, args := strings.ToLower(f[0]), f[1:]
	say := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), f[0]))

	switch cmd {
	case "help", "?":
		say("%s", consoleHelp)
	case "version":
		say("wolftv-agent %s", version)
	case "status":
		_, m := callLocal(handleStatus, "GET", "/status", nil)
		say("%s", formatStatus(m))
	case "players":
		code, m := callLocal(handlePlayers, "GET", "/players", nil)
		if code != 200 {
			say("players: %s (try again in a few seconds)", errText(m, code))
			return
		}
		say("%s", formatPlayers(m))
	case "follow":
		slot, err := strconv.Atoi(first(args))
		if err != nil {
			say("usage: follow <slot>")
			return
		}
		report(say, "follow", callLocalJSON(handleFollow, "POST", "/follow", map[string]any{"slot": slot}))
	case "exec":
		if rest == "" {
			say("usage: exec <console command>")
			return
		}
		report(say, "exec", callLocalJSON(handleExec, "POST", "/exec", map[string]any{"line": rest}))
	case "scene":
		if len(args) != 1 {
			say("usage: scene live|replay|standby|<OBS scene name>")
			return
		}
		report(say, "scene", callLocalJSON(handleScene, "POST", "/scene", map[string]any{"scene": args[0]}))
	case "switch", "start":
		if len(args) == 0 {
			say("usage: %s <ip:port> [ip:port ...]", cmd)
			return
		}
		say("%s: working (probing servers%s)...", cmd, map[bool]string{true: ", launching ET and OBS", false: ""}[cmd == "start"])
		h := handleSwitch
		if cmd == "start" {
			h = handleStart
		}
		report(say, cmd, callLocalJSON(h, "POST", "/"+cmd, map[string]any{"servers": args}))
	case "stop":
		if first(args) != "yes" {
			say("this stops ET and the stream -- type 'stop yes' to confirm")
			return
		}
		report(say, "stop", callLocalJSON(handleStop, "POST", "/stop", nil))
	case "replay":
		if first(args) != "stop" {
			say("usage: replay stop   (start replays from the panel)")
			return
		}
		report(say, "replay stop", callLocalJSON(handleReplayStop, "POST", "/replay/stop", nil))
	case "reload":
		code, m := callLocal(handleReload, "POST", "/reload", nil)
		if code != 200 {
			say("reload: %s", errText(m, code))
			return
		}
		say("reload: applied %v, needs restart %v", m["changed"], m["needs_restart"])
	case "restart":
		say("restart: handing over to a fresh agent; ET keeps running...")
		report(say, "restart", callLocalJSON(handleRestart, "POST", "/restart", nil))
	case "update":
		switch first(args) {
		case "":
			say("update: checking GitHub...")
			code, m := callLocal(handleUpdate, "GET", "/update?check=1", nil)
			if code != 200 {
				say("update: %s", errText(m, code))
				return
			}
			if boolOf(m, "available") {
				say("update: %s is available (running %s) -- type 'update install' to install it", str(m, "latest"), str(m, "current"))
			} else {
				say("update: up to date (running %s, latest release %s)", str(m, "current"), orDash(str(m, "latest")))
			}
		case "install":
			say("update: downloading and verifying...")
			report(say, "update install", callLocalJSON(handleUpdateInstall, "POST", "/update/install", nil))
		default:
			say("usage: update | update install")
		}
	case "twitch":
		if first(args) != "login" {
			say("usage: twitch login")
			return
		}
		consoleTwitchLogin(say)
	case "alert":
		if first(args) != "test" {
			say("usage: alert test")
			return
		}
		report(say, "alert test", callLocalJSON(handleAlertTest, "POST", "/alerts/test", nil))
	case "log":
		n := 20
		if v, err := strconv.Atoi(first(args)); err == nil && v > 0 {
			n = v
		}
		_, m := callLocal(handleLog, "GET", fmt.Sprintf("/log?lines=%d", n), nil)
		if s, _ := m["log"].(string); s != "" {
			say("%s", s)
		} else {
			say("log: %s", errText(m, 200))
		}
	default:
		say("unknown command %q -- type 'help'", f[0])
	}
}

func first(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return strings.ToLower(a[0])
}

type localResult struct {
	code int
	body map[string]any
}

func callLocalJSON(h http.HandlerFunc, method, path string, body any) localResult {
	code, m := callLocal(h, method, path, body)
	return localResult{code, m}
}

// report prints "<what>: ok" or the error the handler returned.
func report(say func(string, ...any), what string, r localResult) {
	if r.code == 200 {
		extra := ""
		if s, ok := r.body["server"].(string); ok && s != "" {
			extra = " -> " + s
		} else if s, ok := r.body["scene"].(string); ok && s != "" {
			extra = " -> " + s
		} else if s, ok := r.body["installed"].(string); ok && s != "" {
			extra = " -> " + s + ", restarting"
		}
		say("%s: ok%s", what, extra)
		return
	}
	say("%s: %s", what, errText(r.body, r.code))
}

func errText(m map[string]any, code int) string {
	if e, ok := m["error"].(string); ok && e != "" {
		return fmt.Sprintf("%s (HTTP %d)", e, code)
	}
	return fmt.Sprintf("HTTP %d", code)
}

// memResponse is a minimal in-memory http.ResponseWriter.
type memResponse struct {
	hdr  http.Header
	code int
	buf  bytes.Buffer
}

func (m *memResponse) Header() http.Header         { return m.hdr }
func (m *memResponse) Write(p []byte) (int, error) { return m.buf.Write(p) }
func (m *memResponse) WriteHeader(c int) {
	if m.code == 0 {
		m.code = c
	}
}

// callLocal runs an API handler in-process with the agent's own token, so a
// console command behaves exactly like the same call from the panel.
func callLocal(h http.HandlerFunc, method, path string, body any) (int, map[string]any) {
	var rd io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://local"+path, rd)
	if err != nil {
		return 500, map[string]any{"error": err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	w := &memResponse{hdr: http.Header{}}
	h(w, req)
	if w.code == 0 {
		w.code = 200
	}
	m := map[string]any{}
	_ = json.Unmarshal(w.buf.Bytes(), &m)
	return w.code, m
}

/* ------------------------------ formatting ------------------------------ */

func str(m map[string]any, k string) string {
	if v, ok := m[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func boolOf(m map[string]any, k string) bool { b, _ := m[k].(bool); return b }

func sub(m map[string]any, k string) map[string]any {
	s, _ := m[k].(map[string]any)
	if s == nil {
		return map[string]any{}
	}
	return s
}

func onOff(b bool, on, off string) string {
	if b {
		return on
	}
	return off
}

// formatStatus turns the /status JSON into a few readable lines.
func formatStatus(m map[string]any) string {
	tele := sub(m, "telemetry")
	audio := sub(m, "audio")
	var b strings.Builder
	state := str(tele, "state")
	if state == "" {
		state = "-"
	}
	fmt.Fprintf(&b, "agent     %s%s\n", str(m, "agent_version"), onOff(boolOf(m, "stale"), "  (snapshot, state lock busy)", ""))
	fmt.Fprintf(&b, "broadcast %s | ET %s%s | state %s\n",
		onOff(boolOf(m, "watchdog"), "ON", "off"),
		onOff(boolOf(m, "et_running"), "running", "stopped"),
		onOff(boolOf(m, "adopted"), " (adopted)", ""), state)
	if srv := str(m, "server"); srv != "" {
		fmt.Fprintf(&b, "server    %s | map %s | following %s\n", srv, orDash(str(tele, "map")), orDash(str(m, "following")))
	}
	fmt.Fprintf(&b, "pipeline  %s | OBS %s | stream %s\n",
		onOff(boolOf(m, "pipeline"), "up", "DOWN"),
		onOff(boolOf(m, "obs_up"), "up", "DOWN"),
		onOff(boolOf(m, "streaming"), "LIVE", "off"))
	fmt.Fprintf(&b, "audio     %s (silent %ss, device %s)\n",
		onOff(boolOf(audio, "ok"), "ok", "PROBLEM"), orDash(str(audio, "silent_sec")), orDash(str(audio, "default_device")))
	if lv := sub(m, "liveness"); len(lv) > 0 {
		keys := make([]string, 0, len(lv))
		for k := range lv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s %ss", k, str(lv, k)))
		}
		fmt.Fprintf(&b, "health    %s\n", strings.Join(parts, ", "))
	}
	if n := str(m, "pipe_hung_count"); n != "" && n != "0" {
		fmt.Fprintf(&b, "hangs     %s (last: %s)\n", n, str(sub(m, "last_hung"), "reason"))
	}
	if lc := sub(m, "last_crash"); len(lc) > 0 {
		fmt.Fprintf(&b, "crash     %s %s: %s\n", str(lc, "time"), str(lc, "subsystem"), str(lc, "summary"))
	}
	return strings.TrimRight(b.String(), "\n")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func formatPlayers(m map[string]any) string {
	list, _ := m["players"].([]any)
	if len(list) == 0 {
		return "no players"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-4s %-7s %-5s %s\n", "slot", "team", "ping", "name")
	for _, p := range list {
		pm, _ := p.(map[string]any)
		mark := ""
		if boolOf(pm, "current") {
			mark = "  <- camera"
		}
		if boolOf(pm, "bot") {
			mark += "  (bot)"
		}
		fmt.Fprintf(&b, "%-4s %-7s %-5s %s%s\n", str(pm, "slot"), str(pm, "team"), str(pm, "ping"), str(pm, "name_clean"), mark)
	}
	return strings.TrimRight(b.String(), "\n")
}

/* ------------------------------ window title ------------------------------ */

// titleInfo is what the window title shows; titleText is pure (tested).
type titleInfo struct {
	desired, etRunning, pipeUp, streaming, obsUp, replay, stale bool
	state, mapName, server                                      string
	percent                                                     int
}

func titleText(t titleInfo) string {
	parts := []string{"WolfTV Agent " + version}
	switch {
	case !t.desired:
		parts = append(parts, "IDLE")
	case !t.etRunning:
		parts = append(parts, "ET DOWN")
	case !t.pipeUp:
		parts = append(parts, "PIPE DOWN")
	case t.replay:
		parts = append(parts, "REPLAY")
	case t.state == "active":
		parts = append(parts, "LIVE")
	case t.state == "downloading":
		parts = append(parts, fmt.Sprintf("DOWNLOADING %d%%", t.percent))
	case t.state != "":
		parts = append(parts, strings.ToUpper(t.state))
	}
	if t.desired && t.server != "" {
		where := t.server
		if t.mapName != "" {
			where = t.mapName + " @ " + t.server
		}
		parts = append(parts, where)
	}
	switch {
	case !t.obsUp:
		parts = append(parts, "OBS DOWN")
	case t.streaming:
		parts = append(parts, "streaming")
	default:
		parts = append(parts, "not streaming")
	}
	if t.stale {
		parts = append(parts, "(busy)")
	}
	return strings.Join(parts, " | ")
}

// currentTitleInfo gathers the title state without ever waiting on st.mu.
func currentTitleInfo() titleInfo {
	var t titleInfo
	if lockWithin(&st.mu, statusLockWait) {
		t.desired = st.desired
		t.etRunning = st.etCmd != nil || st.adopted
		t.pipeUp = st.pipeUp
		t.state = st.tele.State
		t.mapName = st.tele.Map
		t.percent = st.tele.Percent
		t.server = st.currentServer
		st.mu.Unlock()
	} else {
		t.stale = true
	}
	t.obsUp, t.streaming, _ = cachedOBSStatus()
	t.replay = rp != nil && replay.isActive()
	return t
}

// titleLoop keeps the console window title current (every 2 s, only on change).
func titleLoop() {
	last := ""
	for {
		if s := titleText(currentTitleInfo()); s != last {
			setConsoleTitle(s)
			last = s
		}
		time.Sleep(2 * time.Second)
	}
}
