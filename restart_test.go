package main

import (
	"bufio"
	"net"
	"os"
	"testing"
	"time"
)

// fakePipe listens on a random loopback port and handles each connection
// with fn. It returns the address and a stop func.
func fakePipe(t *testing.T, fn func(net.Conn)) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go fn(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestProbePipeAlive(t *testing.T) {
	addr, stop := fakePipe(t, func(c net.Conn) {
		defer c.Close()
		_, _ = c.Write([]byte(`{"type":"hello"}` + "\n"))
		_, _ = bufio.NewReader(c).ReadString('\n')
	})
	defer stop()
	if got := probePipe(addr, 2*time.Second); got != probeAlive {
		t.Fatalf("probePipe = %v, want probeAlive", got)
	}
}

// The ET client replaces its agent connection with every new one: a probe
// that is kicked off by another agent sees an immediate EOF. That is a LIVE
// ET, not a hung one -- this was the /restart bug that killed both ETs.
func TestProbePipeKickedIsNotHung(t *testing.T) {
	addr, stop := fakePipe(t, func(c net.Conn) { _ = c.Close() })
	defer stop()
	start := time.Now()
	got := probePipe(addr, 3*time.Second)
	if got != probeClosed {
		t.Fatalf("probePipe = %v, want probeClosed", got)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("a dropped connection must be recognised at once, took %s", time.Since(start))
	}
}

// A hung ET: the connection is accepted (backlog) but nothing ever answers.
func TestProbePipeSilentIsHung(t *testing.T) {
	addr, stop := fakePipe(t, func(c net.Conn) {
		time.Sleep(2 * time.Second)
		_ = c.Close()
	})
	defer stop()
	if got := probePipe(addr, 300*time.Millisecond); got != probeHung {
		t.Fatalf("probePipe = %v, want probeHung", got)
	}
}

func TestProbePipeDown(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	_ = ln.Close()
	if got := probePipe(addr, time.Second); got != probeDown {
		t.Fatalf("probePipe = %v, want probeDown", got)
	}
}

// After a restart the replacement must not touch ET's pipe while the old
// process still holds the listen address.
func TestWaitForPredecessorWaitsForPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	t.Setenv("WTV_RESTART_REASON", "restart")
	go func() {
		time.Sleep(400 * time.Millisecond)
		_ = ln.Close()
	}()
	start := time.Now()
	waitForPredecessor(addr, 5*time.Second)
	if d := time.Since(start); d < 350*time.Millisecond || d > 3*time.Second {
		t.Fatalf("waitForPredecessor returned after %s, want ~400ms", d)
	}
}

func TestWaitForPredecessorColdStartDoesNotWait(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	os.Unsetenv("WTV_RESTART_REASON")
	start := time.Now()
	waitForPredecessor(ln.Addr().String(), 5*time.Second)
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("cold start waited %s", d)
	}
}

func TestWaitForPredecessorGivesUp(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	t.Setenv("WTV_RESTART_REASON", "restart")
	start := time.Now()
	waitForPredecessor(ln.Addr().String(), 300*time.Millisecond)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("did not give up in time: %s", d)
	}
}
