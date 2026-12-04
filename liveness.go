package main

// Internal liveness: the agent must never hang silently.
//
// Every long-lived loop that matters (director = main loop, the live/replay
// pipeline loops, the watchdog) calls hb.beat(name) at least every few seconds.
// livenessMonitor checks them; if any one has not beaten for liveness_stall_sec
// (default 60) the agent is wedged -- typically a goroutine blocked on I/O or on
// a lock someone holds across I/O. Recovering in-process is not trustworthy at
// that point, so the monitor writes a full goroutine dump (runtime/pprof, so
// the NEXT incident shows the exact blocked frame instead of 34 h of silence),
// logs it, and exits non-zero. The external supervisor (Task Scheduler
// RestartOnFailure, see deploy/) restarts the agent, whose startup
// adoptOrRestartLiveET kills an unresponsive ET and re-adopts a healthy one.

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"sync"
	"time"
)

type heartbeats struct {
	mu   sync.Mutex // leaf lock: never held across anything but map access
	last map[string]time.Time
}

var hb = &heartbeats{last: map[string]time.Time{}}

// beat records that the named loop is alive. Registers it on first use, so a
// loop that never starts (pipeline disabled, replay off) is never monitored.
func (h *heartbeats) beat(name string) {
	h.mu.Lock()
	h.last[name] = time.Now()
	h.mu.Unlock()
}

// forget unregisters a loop that exits on purpose.
func (h *heartbeats) forget(name string) {
	h.mu.Lock()
	delete(h.last, name)
	h.mu.Unlock()
}

// ages returns how long ago each registered loop last beat.
func (h *heartbeats) ages(now time.Time) map[string]time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]time.Duration, len(h.last))
	for k, t := range h.last {
		out[k] = now.Sub(t)
	}
	return out
}

// stalled returns the loops whose last beat is older than limit, sorted.
func stalledLoops(ages map[string]time.Duration, limit time.Duration) []string {
	var out []string
	for k, a := range ages {
		if a > limit {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// livenessExitFn ends the process after a stall. Overridable in tests.
var livenessExitFn = func(code int) {
	markExit(fmt.Sprintf("liveness stall: a core loop stopped answering, exit code %d (see the liveness lines above)", code))
	restoreConsoleBounded()
	os.Exit(code)
}

// livenessExitCode is distinct from a panic restart (2) so the supervisor log
// tells a hang from a crash.
const livenessExitCode = 3

func livenessStallLimit() time.Duration {
	s := cfg.LivenessStallSec
	if s <= 0 {
		s = 60
	}
	return time.Duration(s) * time.Second
}

// livenessMonitor is deliberately free of every agent lock except hb.mu, so it
// keeps running however wedged the rest of the agent is.
func livenessMonitor() {
	for {
		time.Sleep(5 * time.Second)
		if checkLiveness(time.Now()) {
			return
		}
	}
}

// checkLiveness runs one check; returns true if it triggered the exit path.
func checkLiveness(now time.Time) bool {
	limit := livenessStallLimit()
	ages := hb.ages(now)
	stalled := stalledLoops(ages, limit)
	if len(stalled) == 0 {
		return false
	}
	// Every step is bounded: whatever wedged the agent (a stuck console, the
	// log, the disk) must not also stop it from exiting.
	pathCh := make(chan string, 1)
	path := "(dump timed out)"
	if runWithin(10*time.Second, func() { pathCh <- writeGoroutineDump(now, stalled, ages) }) {
		path = <-pathCh
	}
	runWithin(2*time.Second, func() {
		appendCrashesLog(now, "liveness", fmt.Sprintf("stalled: %v", stalled), path)
	})
	runWithin(2*time.Second, func() {
		log.Printf("LIVENESS: %v stalled > %v -- goroutine dump %s -- exiting %d so the supervisor restarts the agent",
			stalled, limit, path, livenessExitCode)
	})
	runWithin(4*time.Second, func() {
		alertNow("liveness", fmt.Sprintf("agent stalled (%v) — goroutine dump written, exiting for a restart", stalled), 3*time.Second)
	})
	if console != nil {
		console.flush(time.Second)
	}
	livenessExitFn(livenessExitCode)
	return true
}

// writeGoroutineDump writes all goroutine stacks (debug=2: full traces with
// wait reasons and durations, e.g. "[IO wait, 47 minutes]") to hang-<ts>.log.
func writeGoroutineDump(now time.Time, stalled []string, ages map[string]time.Duration) string {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "wolftv-agent liveness stall\ntime:     %s\nversion:  %s\npid:      %d\nstalled:  %v\n\nheartbeat ages:\n",
		now.Format(time.RFC3339Nano), version, os.Getpid(), stalled)
	names := make([]string, 0, len(ages))
	for k := range ages {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		fmt.Fprintf(&buf, "  %-18s %v\n", k, ages[k].Round(time.Millisecond))
	}
	buf.WriteString("\n--- goroutines ---\n")
	if p := pprof.Lookup("goroutine"); p != nil {
		_ = p.WriteTo(&buf, 2)
	}
	path := filepath.Join(crashDirOrDefault(), fmt.Sprintf("hang-%s.log", now.Format("20060102-150405.000")))
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		// still get the stacks out somewhere: stderr is captured by the autostart redirect
		log.Println("liveness: write dump failed:", err)
		_, _ = os.Stderr.Write(buf.Bytes())
		return ""
	}
	return path
}

// lockWithin tries to take mu for at most d. Used by HTTP handlers that must
// answer fast even if a lock is (wrongly) held for a long time: they fall back
// to cached state instead of queueing behind it.
func lockWithin(mu *sync.Mutex, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if mu.TryLock() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// runBounded runs an external command with a hard timeout so a wedged
// taskkill / powershell / nvidia-smi can never pin a goroutine forever.
func runBounded(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second // don't wait on inherited pipes after the kill
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return out, fmt.Errorf("%s: timed out after %v", name, timeout)
	}
	return out, err
}
