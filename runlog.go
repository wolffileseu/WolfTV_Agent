package main

// Why did the agent stop? Every way out of the process is recorded, so the
// next start can say how the previous run ended:
//
//   - agent-run.json (next to config.json): this run's pid, version, start,
//     last sign of life (every 30 s, with heap and goroutine count) and, on an
//     orderly exit, the reason (signal, restart, update, crash restart,
//     liveness stall, http server stopped);
//   - crash-fatal.log: what the Go runtime writes when it dies in a way
//     recover() cannot catch ("fatal error: concurrent map writes", out of
//     memory, a panic outside the guarded goroutines) -- all goroutine stacks,
//     which used to go only to the console window and were gone with it;
//   - on start the previous run's file is read: ended normally (reason), died
//     with a runtime error (its first line), or ended without a word (stopped
//     from outside: window closed hard, Task Manager, PC shutdown or sleep,
//     the OS killing it). Logged, and sent as an alert.
//   - every 10 minutes a "health:" line (uptime, memory, goroutines, ET state).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"
)

type runMarker struct {
	PID        int       `json:"pid"`
	Version    string    `json:"version"`
	Started    time.Time `json:"started"`
	Alive      time.Time `json:"alive"`
	HeapMB     float64   `json:"heap_mb"`
	SysMB      float64   `json:"sys_mb"`
	Goroutines int       `json:"goroutines"`
	FatalSize  int64     `json:"fatal_log_size"` // crash-fatal.log size at start
	Exit       string    `json:"exit,omitempty"`
	ExitAt     time.Time `json:"exit_at"`
}

const (
	runBeat        = 30 * time.Second
	runHealthEvery = 10 * time.Minute
	fatalLogMax    = 8 << 20
)

var runState struct {
	sync.Mutex
	cur  runMarker
	done bool // an exit reason is written: no more beats (a successor may own the file)
}

func runFile() string   { return filepath.Join(agentDir(), "agent-run.json") }
func fatalFile() string { return filepath.Join(agentDir(), "crash-fatal.log") }

// startRunLog records this run and returns the report on the previous one
// ("" when there was none). Call once the log is set up.
func startRunLog() string {
	var prev *runMarker
	if b, err := os.ReadFile(runFile()); err == nil {
		var m runMarker
		if json.Unmarshal(b, &m) == nil && m.PID != 0 {
			prev = &m
		}
	}
	fatalSize := setupFatalOutput()
	report := ""
	if prev != nil {
		report = previousRunReport(*prev, readFatalSince(prev.FatalSize), time.Now())
	}
	now := time.Now()
	runState.Lock()
	runState.cur = runMarker{PID: os.Getpid(), Version: version, Started: now, Alive: now, FatalSize: fatalSize}
	runState.done = false
	writeRunLocked()
	runState.Unlock()
	goGuarded("run-heartbeat", runHeartbeat)
	return report
}

// setupFatalOutput sends the runtime's dying words to crash-fatal.log (and
// still to the console). Returns the file's size after this run's header.
func setupFatalOutput() int64 {
	p := fatalFile()
	if fi, err := os.Stat(p); err == nil && fi.Size() > fatalLogMax {
		_ = os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Println("runlog: cannot open", p, err)
		return 0
	}
	fmt.Fprintf(f, "=== agent %s pid %d started %s ===\n", version, os.Getpid(), time.Now().Format(time.RFC3339))
	debug.SetTraceback("all") // every goroutine's stack, not only the failing one
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		log.Println("runlog: crash output:", err)
	}
	fi, _ := f.Stat()
	_ = f.Close() // SetCrashOutput keeps its own duplicate
	if fi == nil {
		return 0
	}
	return fi.Size()
}

// readFatalSince is what the runtime appended to crash-fatal.log after the
// previous run's header ("" = nothing).
func readFatalSince(off int64) string {
	f, err := os.Open(fatalFile())
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() <= off {
		return ""
	}
	n := fi.Size() - off
	if n > 64<<10 {
		n = 64 << 10 // the first lines say what happened
	}
	b := make([]byte, n)
	k, _ := f.ReadAt(b, off)
	b = b[:k]
	// run headers are no crash: skip the leading ones, stop at the next one
	for bytes.HasPrefix(b, []byte("=== agent ")) {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return ""
		}
		b = b[i+1:]
	}
	if i := bytes.Index(b, []byte("\n=== agent ")); i >= 0 {
		b = b[:i+1]
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return ""
	}
	return string(b)
}

// previousRunReport says how the previous run ended. Pure (tested).
func previousRunReport(m runMarker, fatal string, now time.Time) string {
	who := fmt.Sprintf("previous agent run (%s, pid %d, started %s", orUnknown(m.Version), m.PID, m.Started.Format("2006-01-02 15:04:05"))
	ran := ""
	if !m.Alive.IsZero() && !m.Started.IsZero() {
		ran = ", ran " + fmtDuration(m.Alive.Sub(m.Started))
	}
	mem := ""
	if m.Goroutines > 0 {
		mem = fmt.Sprintf(", last seen %s with %.0f MB heap / %.0f MB from the OS / %d goroutines",
			m.Alive.Format("15:04:05"), m.HeapMB, m.SysMB, m.Goroutines)
	}
	if m.Exit != "" {
		return fmt.Sprintf("%s%s) ended normally at %s: %s", who, ran, m.ExitAt.Format("15:04:05"), m.Exit)
	}
	if line := fatalHeadline(fatal); line != "" {
		return fmt.Sprintf("%s%s%s) DIED of a Go runtime error: %q -- all goroutine stacks are in crash-fatal.log (send that file in)", who, ran, mem, line)
	}
	return fmt.Sprintf("%s%s%s) ENDED WITHOUT A WORD: no error, no exit reason -- it was stopped from outside "+
		"(console window closed hard, Task Manager / kill, PC shutdown or sleep, the OS ending it, e.g. out of memory)", who, ran, mem)
}

// fatalHeadline is the first telling line of the runtime's crash output. The
// runtime writes its "fatal error: ..." line only to the console, so without
// it the failing goroutine's stack says what happened and where.
func fatalHeadline(s string) string {
	lines := strings.Split(s, "\n")
	for _, l := range lines {
		l = strings.TrimSpace(l)
		for _, p := range []string{"fatal error:", "panic:", "runtime:", "unexpected fault", "Exception", "SIG"} {
			if strings.HasPrefix(l, p) {
				if len(l) > 200 {
					l = l[:200]
				}
				return l
			}
		}
	}
	// "goroutine N [running]:" then frames "func(...)" / "\tfile:line"
	for i, l := range lines {
		if !strings.HasPrefix(l, "goroutine ") || !strings.Contains(l, "[running]") {
			continue
		}
		var where, ours string
		for _, f := range lines[i+1:] {
			f = strings.TrimSpace(f)
			if f == "" || strings.HasPrefix(f, "goroutine ") {
				break
			}
			if strings.HasPrefix(f, "/") || strings.Contains(f, ".go:") {
				continue // a file:line line
			}
			fn := f
			if j := strings.LastIndexByte(fn, '('); j > 0 && strings.HasSuffix(fn, ")") { // the argument list
				fn = fn[:j]
			}
			if where == "" {
				where = fn
			}
			if strings.HasPrefix(fn, "main.") {
				ours = fn
				break
			}
		}
		out := "Go runtime error in " + where
		if strings.Contains(where, "maps.fatal") || strings.Contains(where, "mapaccess") || strings.Contains(where, "mapassign") {
			out += " (a map used by two goroutines at once)"
		}
		if ours != "" {
			out += ", from " + ours
		}
		return out
	}
	if strings.TrimSpace(s) != "" {
		return "unknown (see crash-fatal.log)"
	}
	return ""
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown version"
	}
	return s
}

// markExit writes why this run ends (the first reason wins). The last write
// of this process to agent-run.json: a replacement started afterwards owns
// the file. Bounded: an exit path (liveness stall, crash) must never wait on
// a wedged disk or lock -- after 2 s the exit goes on without the record.
func markExit(reason string) {
	done := make(chan struct{})
	go func() { // plain go: the crash machinery calls this
		defer func() { _ = recover(); close(done) }()
		markExitNow(reason)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func markExitNow(reason string) {
	runState.Lock()
	defer runState.Unlock()
	if runState.cur.PID == 0 || runState.done {
		return // not started (tests, setup) or already said
	}
	runState.cur.Exit, runState.cur.ExitAt = reason, time.Now()
	runState.done = true
	writeRunLocked()
	log.Println("exit:", reason)
}

// unmarkExit: a planned exit did not happen (the replacement failed to start).
func unmarkExit() {
	runState.Lock()
	defer runState.Unlock()
	if runState.cur.PID == 0 {
		return
	}
	runState.cur.Exit, runState.cur.ExitAt = "", time.Time{}
	runState.done = false
	writeRunLocked()
}

// watchExitSignals: Ctrl+C, the console window closing, SIGTERM from a
// service manager or a system shutdown -- leave the terminal usable, record
// the reason, exit.
func watchExitSignals() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	goGuarded("exit-signal", func() {
		s := <-sig
		restoreConsoleBounded()
		log.Printf("console: %v received -- exiting", s)
		markExit("signal " + s.String() + " (Ctrl+C, console window closed, service stop or system shutdown)")
		if console != nil {
			console.flush(time.Second)
		}
		os.Exit(130)
	})
}

func writeRunLocked() {
	b, err := json.MarshalIndent(runState.cur, "", "  ")
	if err != nil {
		return
	}
	p := runFile()
	if os.WriteFile(p+".tmp", b, 0o644) == nil {
		_ = os.Rename(p+".tmp", p)
	}
}

func runHeartbeat() {
	lastHealth := time.Now()
	for {
		time.Sleep(runBeat)
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		g := runtime.NumGoroutine()
		started, ok := runBeatWrite(ms, g)
		if !ok {
			return
		}
		if time.Since(lastHealth) >= runHealthEvery {
			lastHealth = time.Now()
			log.Printf("health: up %s, heap %.0f MB, from the OS %.0f MB, %d goroutines, %s",
				fmtDuration(time.Since(started)), float64(ms.HeapAlloc)/(1<<20), float64(ms.Sys)/(1<<20), g, healthET())
		}
	}
}

// runBeatWrite records a sign of life; false once an exit reason is written.
func runBeatWrite(ms runtime.MemStats, g int) (time.Time, bool) {
	runState.Lock()
	defer runState.Unlock()
	if runState.done {
		return time.Time{}, false
	}
	runState.cur.Alive = time.Now()
	runState.cur.HeapMB = float64(ms.HeapAlloc) / (1 << 20)
	runState.cur.SysMB = float64(ms.Sys) / (1 << 20)
	runState.cur.Goroutines = g
	writeRunLocked()
	return runState.cur.Started, true
}

// healthET: one line on the live ET for the health log (never waits long).
func healthET() string {
	if !lockWithin(&st.mu, statusLockWait) {
		return "live instance busy"
	}
	defer st.mu.Unlock()
	et := "ET not running"
	if st.etCmd != nil || st.adopted {
		et = "ET running"
	}
	pipe := "pipe down"
	if st.pipeUp {
		pipe = "pipe up"
	}
	return fmt.Sprintf("%s, %s, state %q on %s", et, pipe, st.tele.State, orDash(st.currentServer))
}
