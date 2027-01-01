package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreykaipov/goobs"
	"github.com/andreykaipov/goobs/api/requests/inputs"
	"github.com/gorilla/websocket"
)

// OBS websocket bounds. goobs' defaults (gorilla DefaultDialer: no dial
// timeout, 45 s handshake; 10 s per request) let one wedged OBS hold a caller
// for about a minute per call.
const (
	obsDialTimeout      = 3 * time.Second
	obsHandshakeTimeout = 5 * time.Second
	obsResponseTimeout  = 5 * time.Second
)

// obsOptions are the bounded connection options every OBS client uses.
func obsOptions(extra ...goobs.Option) []goobs.Option {
	nd := &net.Dialer{Timeout: obsDialTimeout, KeepAlive: 15 * time.Second}
	opts := []goobs.Option{
		goobs.WithDialer(&websocket.Dialer{
			NetDialContext:   nd.DialContext,
			HandshakeTimeout: obsHandshakeTimeout,
		}),
		goobs.WithResponseTimeoutDuration(obsResponseTimeout),
	}
	if cfg.ObsPassword != "" {
		opts = append(opts, goobs.WithPassword(cfg.ObsPassword))
	}
	return append(opts, extra...)
}

// obsOn: OBS is used (obs_enabled is absent or true).
func obsOn() bool { return cfg.ObsEnabled == nil || *cfg.ObsEnabled }

var errOBSOff = errStr("OBS is disabled (obs_enabled false)")

func obsClient() (*goobs.Client, error) {
	if !obsOn() {
		return nil, errOBSOff
	}
	return goobs.New(cfg.ObsAddr, obsOptions()...)
}

// obsPID is the OBS this agent launched (0 = none / ended).
var obsPID atomic.Int64

// obsMulti: OBS runs as one of several (obs_args has --multi): never kill
// OBS by name then, it would take the other game's stream down too.
func obsMulti() bool {
	for _, a := range cfg.ObsArgs {
		if strings.EqualFold(strings.TrimSpace(a), "--multi") {
			return true
		}
	}
	return false
}

// killOwnOBS ends OBS on /stop (kill_obs_on_stop): the OBS this agent
// launched, else -- unless several OBS run -- every obs64.exe as before.
func killOwnOBS() {
	if pid := int(obsPID.Load()); pid > 0 {
		killPID(pid, "obs", "stop (kill_obs_on_stop)")
		return
	}
	if obsMulti() {
		log.Println("obs: not closed on stop -- several OBS run (obs_args --multi) and this agent did not launch this one")
		return
	}
	_ = killProcessByName("obs64.exe")
}

// obsWait is how long a starting OBS gets to open its websocket. A portable
// OBS with browser sources can need more than 30 s at a cold start.
const obsWait = 60 * time.Second

// obsLaunchMu serialises ensureOBS, so two callers at once (switch + start)
// never launch two OBS.
var obsLaunchMu sync.Mutex

// obsCmdFromPath: the command line of a process runs obs_path (case and
// slash direction ignored).
func obsCmdFromPath(cmdline, obsPath string) bool {
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "/", "\\")) }
	return obsPath != "" && strings.Contains(norm(cmdline), norm(obsPath))
}

// obsRunningPID: an OBS of obs_path that is already running -- the one this
// agent launched, or one started by hand or by an earlier agent run. 0 = none.
func obsRunningPID() int {
	if pid := int(obsPID.Load()); pid > 0 && pidAlive(pid) {
		return pid
	}
	name := strings.TrimSuffix(filepath.Base(cfg.ObsPath), filepath.Ext(cfg.ObsPath))
	if name == "" {
		return 0
	}
	for _, p := range processCmdlines(name) {
		if obsCmdFromPath(strings.Join(p.args, " "), cfg.ObsPath) {
			return p.pid
		}
	}
	return 0
}

// obsAwait polls the websocket until it answers or the wait is over.
func obsAwait(d time.Duration) (*goobs.Client, error) {
	deadline := time.Now().Add(d)
	var err error
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		var c *goobs.Client
		if c, err = obsClient(); err == nil {
			return c, nil
		}
	}
	return nil, err
}

func ensureOBS() (*goobs.Client, error) {
	if !obsOn() {
		return nil, errOBSOff
	}
	if c, err := obsClient(); err == nil {
		return c, nil
	}
	if cfg.ObsPath == "" {
		return nil, errors.New("obs not reachable and obs_path not configured")
	}
	obsLaunchMu.Lock()
	defer obsLaunchMu.Unlock()
	if c, err := obsClient(); err == nil { // another caller started it meanwhile
		return c, nil
	}
	// Never a second OBS of the same obs_path: with --multi Windows lets it
	// start, and every failed switch used to add one more.
	if pid := obsRunningPID(); pid > 0 {
		log.Printf("obs: %s already runs (pid %d) but websocket %s does not answer -- waiting, not starting a second OBS", cfg.ObsPath, pid, cfg.ObsAddr)
		if c, err := obsAwait(obsWait); err == nil {
			return c, nil
		}
		return nil, fmt.Errorf("OBS runs (pid %d) but its websocket %s does not answer: in that OBS check Tools -> WebSocket Server Settings (server enabled; port and password must match the agent config obs_addr and obs_password); a second OBS was not started", pid, cfg.ObsAddr)
	}
	log.Println("obs: launching", cfg.ObsPath)
	cmd := exec.Command(cfg.ObsPath, append([]string{"--disable-shutdown-check"}, cfg.ObsArgs...)...)
	cmd.Dir = filepath.Dir(cfg.ObsPath)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	obsPID.Store(int64(cmd.Process.Pid))
	go func() { _ = cmd.Wait(); obsPID.CompareAndSwap(int64(cmd.Process.Pid), 0) }()
	if c, err := obsAwait(obsWait); err == nil {
		return c, nil
	}
	return nil, fmt.Errorf("OBS launched but its websocket %s does not answer after %s: check Tools -> WebSocket Server Settings (server enabled; port and password must match the agent config obs_addr and obs_password)", cfg.ObsAddr, obsWait)
}

func setOverlayURL(url string) {
	if cfg.ObsBrowserInput == "" || url == "" {
		return
	}
	obs, err := obsClient()
	if err != nil {
		log.Println("overlay: obs not reachable:", err)
		return
	}
	defer obs.Disconnect()
	_, err = obs.Inputs.SetInputSettings(inputs.NewSetInputSettingsParams().
		WithInputName(cfg.ObsBrowserInput).
		WithInputSettings(map[string]any{"url": url}))
	if err != nil {
		log.Println("overlay: set url failed:", err)
	} else {
		log.Println("overlay: url ->", url)
	}
}

func obsStreamStatus() (obsUp, streaming bool) {
	obs, err := obsClient()
	if err != nil {
		return false, false
	}
	defer obs.Disconnect()
	s, err := obs.Stream.GetStreamStatus()
	if err != nil {
		return true, false
	}
	return true, s.OutputActive
}

// OBS status for /status comes from this poller, so the handler never opens a
// websocket itself (it used to: one fresh OBS connection per /status call).
var obsStatus struct {
	sync.Mutex
	up, streaming bool
	at            time.Time
}

var obsStatusKickCh = make(chan struct{}, 1)

// kickOBSStatus asks the poller for an immediate refresh (after /start, /stop).
func kickOBSStatus() {
	select {
	case obsStatusKickCh <- struct{}{}:
	default:
	}
}

const obsStatusEvery = 5 * time.Second

func obsStatusLoop() {
	if !obsOn() {
		log.Println("obs: disabled (obs_enabled false) -- ET only, no stream")
		return
	}
	for {
		up, streaming := obsStreamStatus()
		obsStatus.Lock()
		obsStatus.up, obsStatus.streaming, obsStatus.at = up, streaming, time.Now()
		obsStatus.Unlock()
		select {
		case <-obsStatusKickCh:
		case <-time.After(obsStatusEvery):
		}
	}
}

func cachedOBSStatus() (up, streaming bool, at time.Time) {
	obsStatus.Lock()
	defer obsStatus.Unlock()
	return obsStatus.up, obsStatus.streaming, obsStatus.at
}
