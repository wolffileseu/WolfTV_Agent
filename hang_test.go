package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain doubles as a fake ET binary: with WTV_FAKE_ET=1 the test executable
// just sits there like a (hung) game process until it is killed. It never
// opens a pipe. Handled before flag parsing, so ET-style "+set ..." args are
// ignored.
func TestMain(m *testing.M) {
	if os.Getenv("WTV_FAKE_ET") == "1" {
		time.Sleep(5 * time.Minute) // safety net: never outlive a test run by much
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// hungClient is a fake ET client that accepts TCP connections and then never
// sends or reads a single byte -- exactly a hung ET whose port is still open.
func hungClient(t *testing.T) (addr string, conns func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
	return ln.Addr().String(), func() int { mu.Lock(); defer mu.Unlock(); return len(held) }
}

// fakeQ3Server answers every getstatus with one map and one player, so
// pickServer accepts it as an alive, non-empty server.
func fakeQ3Server(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 2048)
		for {
			_, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo([]byte("\xff\xff\xff\xffstatusResponse\n\\mapname\\oasis\n0 50 \"Player\"\n"), from)
		}
	}()
	t.Cleanup(func() { pc.Close() })
	return pc.LocalAddr().String()
}

// A write the client never reads must fail at the deadline and be reported as
// a hang -- not block the caller (the old pipeSendRaw ran under st.mu).
func TestPipeConnWriteDeadlineMarksHung(t *testing.T) {
	a, b := net.Pipe() // synchronous: a Write blocks until the peer reads
	defer b.Close()
	hung := make(chan string, 1)
	pc := newPipeConn(a, 150*time.Millisecond, func(r string) { hung <- r })

	start := time.Now()
	if !pc.send(pipeMsg{Cmd: "exec", Line: "snd_restart"}) {
		t.Fatal("send must queue, not fail")
	}
	if d := time.Since(start); d > 20*time.Millisecond {
		t.Fatalf("send blocked the caller for %v", d)
	}
	select {
	case r := <-hung:
		if !strings.Contains(r, "write") {
			t.Fatalf("hung reason %q, want a write timeout", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write deadline did not mark the client hung")
	}
	if !pc.isClosed() {
		t.Fatal("hung connection must be closed")
	}
	if pc.send(pipeMsg{Cmd: "exec", Line: "x"}) {
		t.Fatal("send on a closed connection must report false")
	}
}

// While the writer is stuck, further sends must never block; once the queue is
// full the client is declared hung.
func TestPipeConnQueueFullMarksHung(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	hung := make(chan string, 1)
	pc := newPipeConn(a, time.Minute, func(r string) { hung <- r })

	start := time.Now()
	for i := 0; i < pipeQueueLen+5; i++ {
		pc.send(pipeMsg{Cmd: "exec", Line: "follownext"})
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("sends blocked for %v", d)
	}
	select {
	case r := <-hung:
		if !strings.Contains(r, "queue full") {
			t.Fatalf("hung reason %q, want queue full", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("full queue did not mark the client hung")
	}
}

// queryPlayers against a client that never replies returns after the timeout
// and does not keep st.mu while it waits.
func TestQueryPlayersBoundedAndLockFree(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	go func() { // read (so the write succeeds) but never answer
		buf := make([]byte, 4096)
		for {
			if _, err := b.Read(buf); err != nil {
				return
			}
		}
	}()
	old := st
	st = &instance{name: "live", directs: true}
	t.Cleanup(func() { st = old })
	pc := newPipeConn(a, time.Second, nil)
	defer pc.close()
	st.pipe, st.pipeUp, st.pipeCaps = pc, true, map[string]bool{"query": true}

	done := make(chan bool, 1)
	start := time.Now()
	go func() { _, ok := queryPlayers(300 * time.Millisecond); done <- ok }()
	time.Sleep(50 * time.Millisecond)
	if !lockWithin(&st.mu, 20*time.Millisecond) {
		t.Fatal("st.mu held while waiting for the query reply")
	}
	st.mu.Unlock()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("no reply must mean ok=false")
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("query took %v, want ~300ms", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queryPlayers did not honour its timeout")
	}
}

// The incident, end to end: the ET client accepts TCP but never answers. The
// agent must detect the hang within the deadline, kill ET, let the watchdog
// relaunch it, and /status must keep answering fast the whole time -- even
// while st.mu is held by someone else.
func TestHungClientDetectedKilledRelaunchedStatusAlive(t *testing.T) {
	pipeAddr, conns := hungClient(t)
	q3 := fakeQ3Server(t)

	// Only the fields this test needs are swapped (and restored field by field):
	// fire-and-forget goroutines (overlay-set, livestate-save) still read cfg /
	// configPath after the test, so the struct is never replaced wholesale.
	saved := cfg
	oldSt, oldPath, oldWait := st, configPath, hungPortWait
	t.Cleanup(func() {
		st, hungPortWait = oldSt, oldWait
		cfg.Token, cfg.EtPath, cfg.EtExeName = saved.Token, saved.EtPath, saved.EtExeName
		cfg.ReplayEnabled, cfg.PipeAddr = saved.ReplayEnabled, saved.PipeAddr
		cfg.TeleTimeoutSec, cfg.PipeTimeoutSec, cfg.PipeKeepAliveSec = saved.TeleTimeoutSec, saved.PipeTimeoutSec, saved.PipeKeepAliveSec
		cfg.WatchIntervalSec, cfg.WatchFailLimit = saved.WatchIntervalSec, saved.WatchFailLimit
		cfg.DirMinSec, cfg.DirMaxSec = saved.DirMinSec, saved.DirMaxSec
		_ = oldPath // configPath stays in the temp dir: livestate-save may still be writing
	})
	hungPortWait = 300 * time.Millisecond                  // the fake listener outlives the "process"
	configPath = filepath.Join(t.TempDir(), "config.json") // live-state.json goes there
	t.Setenv("WTV_FAKE_ET", "1")
	cfg.Token = "test-token-0123456789"
	cfg.EtPath = os.Args[0] // this test binary, acting as a fake ET
	cfg.EtExeName = "wtv-test-no-such-process"
	cfg.ReplayEnabled = true // never fall back to a name-based kill sweep
	cfg.PipeAddr = pipeAddr
	cfg.TeleTimeoutSec, cfg.PipeTimeoutSec, cfg.PipeKeepAliveSec = 1, 1, 15
	cfg.WatchIntervalSec, cfg.WatchFailLimit = 60, 3
	cfg.DirMinSec, cfg.DirMaxSec = 120, 300
	in := &instance{name: "live", directs: true, feedEvents: false, pipeAddr: pipeAddr}
	st = in

	// 1) a running (fake) ET with a desired broadcast on a known server
	st.mu.Lock()
	if err := st.spawn([]string{"+connect", q3}); err != nil {
		st.mu.Unlock()
		t.Fatal(err)
	}
	firstPID := st.etCmd.Process.Pid
	firstDone := st.etDone
	st.desired = true
	st.servers = []string{q3}
	st.currentServer = q3
	st.mu.Unlock()
	t.Cleanup(func() {
		st.mu.Lock()
		if st.etCmd != nil && st.etCmd.Process != nil {
			_ = st.etCmd.Process.Kill()
		}
		st.etCmd = nil
		st.desired = false
		st.mu.Unlock()
	})

	go in.pipeLoop()

	// /status through the real server stack (timeouts + TimeoutHandler)
	mux := http.NewServeMux()
	mux.Handle("/status", http.TimeoutHandler(http.HandlerFunc(handleStatus), 10*time.Second, "timeout"))
	srv := httptest.NewUnstartedServer(mux)
	srv.Config = newHTTPServer(mux)
	srv.Start()
	defer srv.Close()
	getStatus := func() (map[string]any, time.Duration) {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+"/status", nil)
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m, time.Since(start)
	}

	// 2) the pipeline connects to the hung client
	deadline := time.Now().Add(5 * time.Second)
	for conns() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("pipeline never connected")
		}
		time.Sleep(20 * time.Millisecond)
	}
	connectedAt := time.Now()

	// /status answers fast while the client is hung ...
	if _, d := getStatus(); d > 100*time.Millisecond {
		t.Fatalf("/status took %v during the hang", d)
	}
	// ... and even while st.mu is held by a (simulated) stuck goroutine.
	st.mu.Lock()
	m, d := getStatus()
	st.mu.Unlock()
	if d > 100*time.Millisecond {
		t.Fatalf("/status took %v with st.mu held", d)
	}
	if m["stale"] != true {
		t.Fatalf("/status with st.mu held must serve the cached snapshot flagged stale, got %v", m)
	}

	// 3) the hang is detected within the deadline and the hung ET is killed
	var hungAt time.Time
	for {
		in.mu.Lock()
		n, at := in.hungCount, in.lastHungAt
		in.mu.Unlock()
		if n > 0 {
			hungAt = at
			break
		}
		if time.Since(connectedAt) > 4*time.Second {
			t.Fatal("hung client not detected")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if lat := hungAt.Sub(connectedAt); lat > 2500*time.Millisecond {
		t.Fatalf("hang detected after %v, want within ~tele_timeout_sec (1s)", lat)
	}
	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("hung ET process was not killed")
	}

	// 4) the watchdog relaunches ET (kicked by the hung handler; run its cycle)
	select {
	case <-wdKick:
	case <-time.After(15 * time.Second):
		t.Fatal("hung handler did not kick the watchdog")
	}
	watchdogCycle()
	st.mu.Lock()
	relaunched := st.etCmd != nil && st.etCmd.Process.Pid != firstPID
	st.mu.Unlock()
	if !relaunched {
		t.Fatal("watchdog did not relaunch ET after the hang")
	}

	// 5) and /status still answers, reporting the hang
	m, d = getStatus()
	if d > 100*time.Millisecond {
		t.Fatalf("/status took %v after the relaunch", d)
	}
	if n, _ := m["pipe_hung_count"].(float64); n < 1 {
		t.Fatalf("/status must report the hang, got pipe_hung_count=%v", m["pipe_hung_count"])
	}
}

func TestStalledLoops(t *testing.T) {
	ages := map[string]time.Duration{
		"director": 2 * time.Second, "watchdog": 61 * time.Second, "pipeline-live": 5 * time.Minute,
	}
	got := stalledLoops(ages, time.Minute)
	if strings.Join(got, ",") != "pipeline-live,watchdog" {
		t.Fatalf("stalled=%v", got)
	}
}

// A core loop that stops beating writes a goroutine dump and exits non-zero.
func TestLivenessStallDumpsAndExits(t *testing.T) {
	oldExit, oldDir, oldStall := livenessExitFn, crashDir, cfg.LivenessStallSec
	t.Cleanup(func() {
		livenessExitFn, crashDir, cfg.LivenessStallSec = oldExit, oldDir, oldStall
		hb.forget("test-stalled")
	})
	crashDir = t.TempDir()
	cfg.LivenessStallSec = 60
	code := -1
	livenessExitFn = func(c int) { code = c }

	now := time.Now()
	hb.beat("test-stalled")
	if checkLiveness(now) {
		t.Fatal("a fresh heartbeat must not trigger")
	}
	if !checkLiveness(now.Add(61 * time.Second)) {
		t.Fatal("a 61s-old heartbeat must trigger")
	}
	if code != livenessExitCode || code == 0 {
		t.Fatalf("exit code %d, want %d", code, livenessExitCode)
	}
	dumps, _ := filepath.Glob(filepath.Join(crashDir, "hang-*.log"))
	if len(dumps) != 1 {
		t.Fatalf("want one hang dump, got %v", dumps)
	}
	b, _ := os.ReadFile(dumps[0])
	if !strings.Contains(string(b), "test-stalled") || !strings.Contains(string(b), "goroutine ") {
		t.Fatalf("dump lacks the stalled loop or the goroutine stacks:\n%.400s", b)
	}
}

func TestLockWithin(t *testing.T) {
	var mu sync.Mutex
	if !lockWithin(&mu, time.Millisecond) {
		t.Fatal("free mutex must lock")
	}
	start := time.Now()
	if lockWithin(&mu, 30*time.Millisecond) {
		t.Fatal("held mutex must not lock")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("lockWithin overran: %v", d)
	}
	mu.Unlock()
}
