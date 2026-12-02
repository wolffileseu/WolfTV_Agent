package main

// Console output that can never block the agent.
//
// The agent runs in a visible console window (Task Scheduler -> cmd.exe). On
// Windows, clicking into that window starts a QuickEdit selection, and while
// it is active EVERY write to the console blocks -- until someone presses Esc
// or Enter, possibly days later. The log used to go through
// io.MultiWriter(os.Stdout, file), so a blocked console also stopped the log
// file and every goroutine calling log.Printf (some while holding st.mu).
//
// Two defences:
//   - disableQuickEdit() (platform_*.go) turns QuickEdit off at startup;
//   - the console is written by its own goroutine from a bounded queue. A
//     blocked console only drops console lines; the log file -- written first,
//     synchronously -- always gets everything.

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

type asyncConsole struct {
	w       io.Writer
	ch      chan []byte
	pending atomic.Int64 // queued + being written
	dropped atomic.Int64 // since the last drop notice
	total   atomic.Int64 // dropped since start (reported on /status)
}

const consoleQueueLen = 4096

func newAsyncConsole(w io.Writer) *asyncConsole {
	c := &asyncConsole{w: w, ch: make(chan []byte, consoleQueueLen)}
	go c.run() // deliberately unguarded: a panic in a console write must not trigger a restart loop
	return c
}

// Write never blocks: the line is queued or, if the console is stuck and the
// queue is full, dropped (counted).
func (c *asyncConsole) Write(p []byte) (int, error) {
	b := append([]byte(nil), p...)
	c.pending.Add(1)
	select {
	case c.ch <- b:
	default:
		c.pending.Add(-1)
		c.dropped.Add(1)
		c.total.Add(1)
	}
	return len(p), nil
}

func (c *asyncConsole) run() {
	for b := range c.ch {
		if d := c.dropped.Swap(0); d > 0 {
			fmt.Fprintf(c.w, "[console: %d log line(s) dropped while the console was blocked -- the log file has them]\n", d)
		}
		_, _ = c.w.Write(b)
		c.pending.Add(-1)
	}
}

// flush waits up to timeout for queued lines to reach the console (used right
// before a deliberate exit). Returns false if the console is stuck.
func (c *asyncConsole) flush(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for c.pending.Load() > 0 {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// droppedTotal is how many console lines were dropped since start.
func (c *asyncConsole) droppedTotal() int64 {
	if c == nil {
		return 0
	}
	return c.total.Load()
}

// logSink writes every log line to the file first (synchronously, so the file
// is complete), then hands it to the non-blocking console.
type logSink struct {
	file    io.Writer // nil = console only
	console io.Writer
}

func (s logSink) Write(p []byte) (int, error) {
	if s.file != nil {
		_, _ = s.file.Write(p)
	}
	_, _ = s.console.Write(p)
	return len(p), nil
}

// console is the agent's console writer (nil until main sets it up).
var console *asyncConsole

// runWithin runs fn on its own goroutine and waits at most d for it. Used on
// exit paths that must finish even if logging or the disk is wedged.
func runWithin(d time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
