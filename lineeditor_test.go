package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func feedAll(e *lineEditor, s string) (lines []string) {
	for _, r := range s {
		if l, ok := e.feed(r); ok {
			lines = append(lines, l)
		}
	}
	return
}

// The core promise: output arriving while the operator types is printed on
// its own line, and the half-typed input is redrawn below it.
func TestEditorOutputAboveInput(t *testing.T) {
	var out syncBuf
	e := newLineEditor(&out)
	e.start()
	feedAll(e, "sta")
	_, _ = e.Write([]byte("2026/12/02 18:40:24 watchdog: ok\n"))

	got := out.String()
	want := "\r> " + "sta" + "\r" + strings.Repeat(" ", 5) + "\r" + "2026/12/02 18:40:24 watchdog: ok\n" + "\r> sta"
	if got != want {
		t.Fatalf("output\n got %q\nwant %q", got, want)
	}
	if l := feedAll(e, "tus\r"); len(l) != 1 || l[0] != "status" {
		t.Fatalf("line after interleaved output = %v, want [status]", l)
	}
}

func TestEditorNoNewlineOutputGetsOne(t *testing.T) {
	var out syncBuf
	e := newLineEditor(&out)
	e.start()
	_, _ = e.Write([]byte("partial"))
	if !strings.HasSuffix(out.String(), "partial\n\r> ") {
		t.Fatalf("got %q", out.String())
	}
	out.Reset()
	_, _ = e.Write([]byte("\033]0;title\007")) // terminal title: no newline
	if strings.Contains(out.String(), "\007\n") {
		t.Fatalf("newline added after title escape: %q", out.String())
	}
}

func TestEditorKeys(t *testing.T) {
	var out syncBuf
	e := newLineEditor(&out)
	e.start()

	if l := feedAll(e, "statx\x7fus\r\n"); len(l) != 1 || l[0] != "status" { // Backspace + CRLF once
		t.Fatalf("backspace/CRLF: %v", l)
	}
	if l := feedAll(e, "\r   \r"); len(l) != 0 { // empty lines run nothing
		t.Fatalf("empty: %v", l)
	}
	if l := feedAll(e, "garbage\x15help\r"); len(l) != 1 || l[0] != "help" { // Ctrl+U
		t.Fatalf("ctrl+u: %v", l)
	}
	if l := feedAll(e, "\x1b[15~\x1bOPlog\t\r"); len(l) != 1 || l[0] != "log" { // F-keys, Tab ignored
		t.Fatalf("escape sequences: %v", l)
	}
	if l := feedAll(e, "äöü 3\r"); len(l) != 1 || l[0] != "äöü 3" {
		t.Fatalf("unicode: %v", l)
	}
}

func TestEditorHistory(t *testing.T) {
	var out syncBuf
	e := newLineEditor(&out)
	e.start()
	feedAll(e, "status\rfollow 3\r")
	up, down := "\x1b[A", "\x1b[B"

	if l := feedAll(e, up+"\r"); len(l) != 1 || l[0] != "follow 3" {
		t.Fatalf("up: %v", l)
	}
	// after running "follow 3" again it is not duplicated: up,up = status
	if l := feedAll(e, up+up+"\r"); len(l) != 1 || l[0] != "status" {
		t.Fatalf("up up: %v", l)
	}
	// browsing away and back down restores the unfinished line
	if l := feedAll(e, "pla"+up+down+"yers\r"); len(l) != 1 || l[0] != "players" {
		t.Fatalf("down restores draft: %v", l)
	}
	if l := feedAll(e, up+up+up+up+up+up+"\r"); len(l) != 1 || l[0] != "status" { // stops at oldest
		t.Fatalf("oldest: %v", l)
	}
}

// Before start (or after stop) the editor is a plain pass-through.
func TestEditorInactivePassThrough(t *testing.T) {
	var out syncBuf
	e := newLineEditor(&out)
	_, _ = e.Write([]byte("line\n"))
	e.start()
	e.stop()
	_, _ = e.Write([]byte("after\n"))
	if got := out.String(); got != "line\n\r> \r  \rafter\n" {
		t.Fatalf("got %q", got)
	}
}

type runeSource struct{ rs []rune }

func (s *runeSource) NextRune() (rune, error) {
	if len(s.rs) == 0 {
		return 0, errors.New("eof")
	}
	r := s.rs[0]
	s.rs = s.rs[1:]
	return r, nil
}

// rawInputLoop runs finished lines as commands; answers appear above the prompt.
func TestRawInputLoopRunsCommands(t *testing.T) {
	withTestInstance(t)
	var out syncBuf
	e := newLineEditor(&out)
	old := consoleOut
	consoleOut = e
	t.Cleanup(func() { consoleOut = old })
	e.start()

	rawInputLoop(&runeSource{[]rune("version\r")}, e)
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(out.String(), "wolftv-agent "+version) {
		if time.Now().After(deadline) {
			t.Fatalf("command not run:\n%q", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
