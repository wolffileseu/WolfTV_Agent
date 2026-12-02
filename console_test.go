package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// blockingWriter behaves like a Windows console in a QuickEdit selection:
// every Write blocks until release is closed.
type blockingWriter struct {
	release chan struct{}
	mu      sync.Mutex
	buf     bytes.Buffer
}

func newBlockingWriter() *blockingWriter { return &blockingWriter{release: make(chan struct{})} }

func (b *blockingWriter) Write(p []byte) (int, error) {
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuf) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Reset()
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// A frozen console must neither block the caller nor cost a single line in
// the log file.
func TestFrozenConsoleNeverBlocksAndFileGetsEverything(t *testing.T) {
	con := newBlockingWriter()
	defer close(con.release)
	ac := newAsyncConsole(con)
	file := &syncBuf{}
	lg := log.New(logSink{file: file, console: ac}, "", 0)

	const n = consoleQueueLen + 500
	start := time.Now()
	for i := 0; i < n; i++ {
		lg.Printf("line %d", i)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("logging %d lines with a frozen console took %v", n, d)
	}
	if got := strings.Count(file.String(), "\n"); got != n {
		t.Fatalf("log file has %d lines, want %d", got, n)
	}
	if ac.droppedTotal() == 0 {
		t.Fatal("a full console queue must drop (and count) lines, not block")
	}
	if ac.flush(50 * time.Millisecond) {
		t.Fatal("flush must report a stuck console")
	}
}

// Once the console unfreezes, queued lines come out and the drop is announced.
func TestConsoleRecoversAndReportsDrops(t *testing.T) {
	con := newBlockingWriter()
	ac := newAsyncConsole(con)
	for i := 0; i < consoleQueueLen+10; i++ {
		fmt.Fprintf(ac, "l%d\n", i)
	}
	close(con.release)
	if !ac.flush(3 * time.Second) {
		t.Fatal("console did not drain after unfreezing")
	}
	fmt.Fprintln(ac, "after") // the queue has room again
	if !ac.flush(3 * time.Second) {
		t.Fatal("console did not write the later line")
	}
	con.mu.Lock()
	out := con.buf.String()
	con.mu.Unlock()
	if !strings.Contains(out, "dropped while the console was blocked") || !strings.Contains(out, "after\n") {
		t.Fatalf("missing drop notice or later line:\n%.300s", out)
	}
}

// The liveness exit must happen even when logging itself is wedged.
func TestLivenessExitsEvenIfLogIsBlocked(t *testing.T) {
	oldExit, oldDir, oldStall, oldOut := livenessExitFn, crashDir, cfg.LivenessStallSec, log.Writer()
	blocked := newBlockingWriter()
	t.Cleanup(func() {
		close(blocked.release) // let the stuck log call finish before swapping output back
		time.Sleep(20 * time.Millisecond)
		log.SetOutput(oldOut)
		livenessExitFn, crashDir, cfg.LivenessStallSec = oldExit, oldDir, oldStall
		hb.forget("test-wedged")
	})
	crashDir = t.TempDir()
	cfg.LivenessStallSec = 60
	exited := make(chan int, 1)
	livenessExitFn = func(c int) { exited <- c }
	log.SetOutput(blocked)

	hb.beat("test-wedged")
	go checkLiveness(time.Now().Add(2 * time.Minute))
	select {
	case code := <-exited:
		if code != livenessExitCode {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("liveness did not exit while the log was blocked")
	}
	if dumps, _ := filepath.Glob(filepath.Join(crashDir, "hang-*.log")); len(dumps) != 1 {
		t.Fatalf("want the goroutine dump on disk, got %v", dumps)
	}
	if _, err := os.Stat(filepath.Join(crashDir, "crashes.log")); err != nil {
		t.Fatalf("crashes.log entry missing: %v", err)
	}
}
