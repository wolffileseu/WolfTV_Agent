package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

// Agent self-restart + adoption of an already-running ET, so a config change
// that needs a restart does not require remote access to the box.
//
// ET HANDLING (the deliberate choice): /restart LEAVES the live ET running and
// re-execs the agent; the new process re-attaches to ET through the control
// pipe (adoptLiveET). Killing ET would drop the broadcast for the whole restart;
// leaving it up is seamless AS LONG AS the pipeline can reconnect -- and the
// stock pipeLoop could NOT (it dialed only when it owned the child handle), so
// adoption was added to make re-attach actually work. This path needs a live
// check on the Windows box; it cannot be exercised without a real ET + OBS.

// reexec spawns a fresh copy of this agent with the same executable, arguments
// and working directory, inheriting the console streams. The child outlives the
// parent (no job object on Windows; orphaned-but-alive on exit).
func reexec() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return reexecAs(exe, "restart")
}

// reexecAs starts exe as the replacement; reason reaches the new process (its
// start alert says why it started) via WTV_RESTART_REASON.
func reexecAs(exe, reason string) error {
	markExit("re-exec (" + reason + ")") // before the replacement reads agent-run.json
	if s := os.Getenv("WTV_SUPERVISOR"); s != "" {
		// systemd (Restart=always) or the container's loop starts the next
		// agent as soon as this one exits: spawning one here would run two.
		log.Printf("restart: supervised by %s -- exiting, the supervisor starts the new agent", s)
		return nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "WTV_RESTART_REASON="+reason)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// The replacement inherits this console: hand it over in normal mode (it
	// switches to raw mode itself); take it back if the spawn fails.
	restoreConsoleBounded()
	if err := cmd.Start(); err != nil {
		unmarkExit()        // still running
		go reapplyConsole() // plain go: goGuarded here would form an init cycle via the crash restart
		return err
	}
	return nil
}

// POST /restart -> re-exec the agent process. Refuses while a replay is in
// flight so a restart can't strand the broadcast on the replay scene.
func handleRestart(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if rp != nil && replay.isActive() {
		writeJSON(w, 409, map[string]string{"error": "a replay is in flight; retry once it finishes"})
		return
	}
	// Spawn the replacement first, so we only exit if it actually started. The
	// child retries the HTTP bind until this process releases the port.
	if err := reexec(); err != nil {
		log.Println("restart: re-exec failed, staying up:", err)
		writeJSON(w, 500, map[string]string{"error": "re-exec failed: " + err.Error()})
		return
	}
	if os.Getenv("WTV_SUPERVISOR") == "" {
		log.Println("restart: replacement spawned; live ET left running for it to adopt -- exiting")
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	// exit after the response has a moment to flush.
	goGuarded("restart-exit", func() {
		time.Sleep(400 * time.Millisecond)
		os.Exit(0)
	})
}

// pipeReachable reports whether something accepts a connection on addr, i.e.
// whether an ET control pipe is up. Used to detect a running ET at startup and,
// in the watchdog, to confirm a suspected-dead adopted ET is really gone before
// relaunching (double-spawn guard).
func pipeReachable(addr string) bool {
	if addr == "" {
		return false
	}
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// adoptLiveET checks whether the live ET is already running (its control pipe
// accepts a connection) and, if so, marks the live instance adopted so pipeLoop
// re-attaches and the broadcast survives an agent restart. It recovers the
// server pool / password / overlay from live-state.json so the watchdog can
// RELAUNCH the adopted ET if it later dies -- adoption changes what the watchdog
// knows, not whether it acts. A brief restart-grace lets the pipe reattach
// before the watchdog judges liveness. On a cold start nothing answers the pipe
// and this is a no-op. Called before pipeLoop.
func adoptLiveET() {
	if !pipeReachable(cfg.PipeAddr) {
		return // no ET running -> normal cold start, wait for /start
	}
	st.mu.Lock()
	if st.etCmd != nil || st.adopted {
		st.mu.Unlock()
		return // a deploy spawned or adopted the live ET meanwhile
	}
	st.desired = true
	st.adopted = true
	st.restartDeadline = time.Now().Add(adoptGraceSec * time.Second)
	if ls, err := loadLiveState(); err == nil {
		st.servers = ls.Servers
		st.password = ls.Password
		st.overlayURL = ls.OverlayURL
		if ls.CurrentServer != "" {
			st.currentServer = ls.CurrentServer
		}
		log.Printf("adopt: recovered live-state (%d servers, on %q) -- watchdog can relaunch if ET dies",
			len(ls.Servers), ls.CurrentServer)
	} else {
		log.Printf("adopt: WARNING no recoverable live-state (%v) -- if this ET dies the watchdog "+
			"will alert but cannot relaunch until a panel /start", err)
	}
	st.mu.Unlock()
	log.Printf("adopt: live ET already running on %s -- re-attaching, broadcast preserved", cfg.PipeAddr)
}

// pipeProbe is the outcome of probing ET's control pipe.
type pipeProbe int

const (
	probeAlive  pipeProbe = iota // ET answered with a line: alive
	probeClosed                  // ET accepted and closed / reset: alive, but another agent took the pipe
	probeHung                    // nothing within the timeout: main loop dead
	probeDown                    // nobody listens
)

// probePipe is a stronger liveness test than pipeReachable: it dials, sends
// hello, and waits briefly for ANY line back from the ET client. A hung ET can
// still accept a TCP connection (winsock backlog) while its main loop is dead
// -- that shows up as a read TIMEOUT. An immediate EOF/reset is the opposite: ET
// is running its loop, it accepted us and then dropped us, because the client
// serves one agent at a time and a newer connection replaced ours (a second
// agent process is still attached, e.g. the predecessor during /restart).
func probePipe(addr string, timeout time.Duration) pipeProbe {
	if addr == "" {
		return probeDown
	}
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return probeDown
	}
	defer c.Close()
	b, _ := json.Marshal(pipeHello())
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write(append(b, '\n')); err != nil {
		return probeClosed
	}
	_ = c.SetReadDeadline(time.Now().Add(timeout))
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64*1024), 64*1024)
	if sc.Scan() {
		return probeAlive
	}
	var ne net.Error
	if errors.As(sc.Err(), &ne) && ne.Timeout() {
		return probeHung
	}
	return probeClosed
}

// pipeHealthy reports whether ET answered the probe (see probePipe).
func pipeHealthy(addr string, timeout time.Duration) bool {
	return probePipe(addr, timeout) == probeAlive
}

// waitForPredecessor: after /restart, an update install or a crash re-exec the
// previous agent process lives on for a moment -- still attached to ET's
// control pipe, and its pipeline loop reconnects when kicked. ET serves one
// agent connection and every new one replaces the old, so probing the pipe now
// makes the two processes knock each other off it: the probe saw an EOF, took
// it for a hung ET and killed both ET instances. Wait until the predecessor has
// released the HTTP listen address, i.e. has exited, before touching the pipe.
// A cold start (no restart reason) does not wait.
func waitForPredecessor(listen string, max time.Duration) {
	if os.Getenv("WTV_RESTART_REASON") == "" || listen == "" {
		return
	}
	deadline := time.Now().Add(max)
	for {
		ln, err := net.Listen("tcp", listen)
		if err == nil {
			_ = ln.Close()
			return
		}
		if time.Now().After(deadline) {
			log.Printf("restart: previous agent still holds %s after %s -- continuing", listen, max)
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// adoptOrRestartLiveET is the crash-restart-friendly variant of adoptLiveET: if
// something is answering the pipe AND is genuinely alive, adopt it (existing
// behaviour); if TCP dial succeeds but the pipeline is dead (hung ET), kill the
// ET so the watchdog can bring it back cleanly. This removes the "RDP in and
// close all ET processes" manual dance after a hard crash.
//
// Only a read TIMEOUT counts as hung. An ET that accepts and drops us is alive
// (another agent holds the pipe): retry, and adopt it even if the pipe stays
// contested -- killing a running broadcast on that evidence is never right.
func adoptOrRestartLiveET() {
	if !pipeReachable(cfg.PipeAddr) {
		if os.Getenv("WTV_RESTART_REASON") == "" || cfg.PipeAddr == "" {
			return // no ET running -> normal cold start, wait for /start
		}
		// after an update or restart the live ET normally still runs: give its
		// pipe a few more tries before calling it a cold start
		ok := false
		for i := 0; i < 5 && !ok; i++ {
			time.Sleep(time.Second)
			ok = pipeReachable(cfg.PipeAddr)
		}
		if !ok {
			log.Printf("adopt: no live ET answers on %s -- cold start (looking again for %s)", cfg.PipeAddr, lateAdoptFor)
			lateAdopting.Store(true) // before the angle loop's first look
			goGuarded("late-adopt", lateAdopt)
			return
		}
	}
	res := probeHung
	for attempt := 1; attempt <= 4; attempt++ {
		res = probePipe(cfg.PipeAddr, 5*time.Second)
		if res != probeClosed {
			break
		}
		log.Printf("adopt: live pipe %s dropped the probe (another agent attached?) -- retry %d/3", cfg.PipeAddr, attempt)
		time.Sleep(time.Second)
	}
	switch res {
	case probeAlive, probeClosed:
		adoptLiveET()
		return
	case probeDown:
		return // ET went away between the checks: cold start
	}
	log.Printf("adopt: live pipe %s accepts connections but is unresponsive -- "+
		"killing the hung ET so the watchdog can restart it cleanly", cfg.PipeAddr)
	// The hung ET does not answer its pipeline, so we cannot send `quit`: kill
	// the process that owns the live pipe port -- by PID, so a replay ET a
	// previous agent left running is not taken with it.
	killLiveETHard()
	// give Windows a moment to release winsock/window/handles.
	time.Sleep(2 * time.Second)
	// Even though there is now no ET, recover the pool so the watchdog can
	// relaunch (fresh start) without the operator having to hit /start.
	if ls, err := loadLiveState(); err == nil && len(ls.Servers) > 0 {
		st.mu.Lock()
		st.desired = true
		st.servers = ls.Servers
		st.password = ls.Password
		st.overlayURL = ls.OverlayURL
		st.currentServer = ls.CurrentServer
		st.mu.Unlock()
		log.Printf("adopt: recovered live-state (%d servers) -- watchdog will relaunch",
			len(ls.Servers))
	} else {
		log.Println("adopt: no live-state to auto-relaunch; waiting for a panel /start")
	}
}

// serveWithRetry binds the listen address, retrying briefly if it is still held
// by a just-exiting previous process (the /restart handoff), then serves.
func serveWithRetry(addr string, h http.Handler) error {
	var (
		ln  net.Listener
		err error
	)
	for i := 0; i < 30; i++ {
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		if !strings.Contains(err.Error(), "in use") &&
			!strings.Contains(err.Error(), "already") {
			return err // a real bind error, not the handoff race
		}
		if i == 0 {
			log.Printf("listen: %s busy (previous process exiting?), retrying", addr)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if ln == nil {
		return err
	}
	return newHTTPServer(h).Serve(ln)
}

// slowHandlerTimeout bounds the long routes (/start, /switch, /stop); every
// other route gets http_handler_timeout_sec. WriteTimeout sits above both so
// the handler timeout, not a cut connection, is what a client sees.
const slowHandlerTimeout = 3 * time.Minute

// newHTTPServer: never let a slow or silent client hold a connection, and
// never let a handler hold one forever (the stock http.Serve has no timeouts at
// all -- during a hang the port accepted connections and never answered).
func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      slowHandlerTimeout + 30*time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

const lateAdoptFor = 2 * time.Minute

// lateAdopting: the late look for the live ET runs (its ET may run without an
// answering pipe yet -- the stray sweep and the angle loop leave it alone).
// lateAdoptCancel: /stop ended it.
var lateAdopting, lateAdoptCancel atomic.Bool

// lateAdopt: after an update/restart the new agent did not reach the live ET's
// pipe at once (seen on Windows: the live ET kept streaming, unmanaged, free
// cam, and the angles were stopped). Keep looking for a while; adopt it as soon
// as it answers, unless a /start already took over or /stop ended it.
func lateAdopt() {
	lateAdopting.Store(true)
	defer lateAdopting.Store(false)
	deadline := time.Now().Add(lateAdoptFor)
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Second)
		if lateAdoptCancel.Load() {
			return
		}
		// hold deployMu: a /start or /switch arriving meanwhile must not have
		// its fresh ET adopted with old state, or killed as "hung" while loading
		if !deployMu.TryLock() {
			continue // a deploy runs: it decides about the live ET
		}
		st.mu.Lock()
		busy := st.desired || st.etCmd != nil || st.adopted
		st.mu.Unlock()
		if busy || lateAdoptCancel.Load() {
			deployMu.Unlock()
			return
		}
		// one probe; a live ET that answers is taken over, anything else is
		// left alone (never killed from here)
		if res := probePipe(cfg.PipeAddr, 5*time.Second); res == probeAlive || res == probeClosed {
			log.Printf("adopt: live ET on %s answers now -- taking it over", cfg.PipeAddr)
			adoptLiveET()
			deployMu.Unlock()
			return
		}
		deployMu.Unlock()
	}
	log.Printf("adopt: no live ET answered on %s within %s -- waiting for a panel /start", cfg.PipeAddr, lateAdoptFor)
}
