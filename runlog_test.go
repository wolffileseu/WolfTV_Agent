package main

import (
	"strings"
	"testing"
	"time"
)

func TestPreviousRunReport(t *testing.T) {
	start := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := runMarker{PID: 42, Version: "v1.13.0", Started: start, Alive: start.Add(2 * time.Hour), HeapMB: 30, SysMB: 60, Goroutines: 90}

	ok := m
	ok.Exit, ok.ExitAt = "re-exec (update to v1.13.1)", start.Add(time.Hour)
	if r := previousRunReport(ok, "", time.Now()); !strings.Contains(r, "ended normally") || !strings.Contains(r, "update to v1.13.1") {
		t.Fatalf("normal: %s", r)
	}
	fatal := "fatal error: concurrent map writes\n\ngoroutine 12 [running]:\nmain.x()\n"
	if r := previousRunReport(m, fatal, time.Now()); !strings.Contains(r, "DIED") || !strings.Contains(r, "concurrent map writes") || !strings.Contains(r, "90 goroutines") {
		t.Fatalf("fatal: %s", r)
	}
	if r := previousRunReport(m, "", time.Now()); !strings.Contains(r, "WITHOUT A WORD") || !strings.Contains(r, "ran 2h") {
		t.Fatalf("silent: %s", r)
	}
	if got := fatalHeadline("panic: boom\n\ngoroutine 1"); got != "panic: boom" {
		t.Fatalf("headline %q", got)
	}
}

func TestRunMarkerFiles(t *testing.T) {
	dir := t.TempDir()
	old := configPath
	configPath = dir + "/config.json"
	defer func() {
		configPath = old
		runState.Lock()
		runState.cur, runState.done = runMarker{}, true // stop this test's heartbeat
		runState.Unlock()
	}()

	if r := startRunLog(); r != "" {
		t.Fatalf("first start reported %q", r)
	}
	markExit("signal terminated")
	markExit("second reason loses")
	r := startRunLog() // the next run reads it
	if !strings.Contains(r, "ended normally") || !strings.Contains(r, "signal terminated") {
		t.Fatalf("after exit: %s", r)
	}
	// no exit reason written: a silent end
	runState.Lock()
	runState.done = true // keep the file as a dead run left it
	runState.Unlock()
	if r := startRunLog(); !strings.Contains(r, "WITHOUT A WORD") {
		t.Fatalf("silent end: %s", r)
	}
	if s := readFatalSince(0); s != "" {
		t.Fatalf("own headers counted as a crash: %q", s)
	}
}

func TestFatalHeadlineFromStack(t *testing.T) {
	s := "\ngoroutine 23 [running]:\ninternal/runtime/maps.fatal({0x4af7e8?, 0x0?})\n\t/usr/lib/go/src/runtime/panic.go:1046 +0x18\nmain.(*instance).noteX(...)\n\t/src/angles.go:14 +0x28\ncreated by main.main in goroutine 1\n"
	got := fatalHeadline(s)
	if !strings.Contains(got, "maps.fatal") || !strings.Contains(got, "two goroutines") || !strings.Contains(got, "main.(*instance).noteX") {
		t.Fatalf("headline %q", got)
	}
}
