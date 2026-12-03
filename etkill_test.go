package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The pipe owner is found by its listening port: our own listener -> our PID
// (which pipeOwnerPID refuses, so the agent never kills itself).
func TestPidListeningOnFindsOwner(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip()
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if got := pidListeningOn(port); got != os.Getpid() {
		t.Fatalf("pidListeningOn(%d) = %d, want %d", port, got, os.Getpid())
	}
	if got := pipeOwnerPID(ln.Addr().String()); got != 0 {
		t.Fatalf("pipeOwnerPID must not return the agent itself, got %d", got)
	}
	ln.Close()
	if got := pidListeningOn(port); got != 0 {
		t.Fatalf("closed port still owned by %d", got)
	}
}

// killPipeOwner kills exactly the process on the port, nothing else with the
// same name.
func TestKillPipeOwnerKillsOnlyThatProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs python3 on linux")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 missing")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	listen := "import socket,time\ns=socket.socket();s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1)\ns.bind(('127.0.0.1'," + strconv.Itoa(port) + "));s.listen(1)\ntime.sleep(30)"
	victim := exec.Command("python3", "-c", listen)
	bystander := exec.Command("python3", "-c", "import time;time.sleep(30)")
	for _, c := range []*exec.Cmd{victim, bystander} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer c.Process.Kill()
	}
	addr := "127.0.0.1:" + strconv.Itoa(port)
	for i := 0; i < 50 && !pipeReachable(addr); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if !killPipeOwner(addr, "test") {
		t.Fatal("owner not killed")
	}
	done := make(chan error, 1)
	go func() { done <- victim.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("victim still running")
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(bystander.Process.Pid)); err != nil {
		t.Fatal("bystander with the same name was killed")
	}
}

// After an agent restart / update the live ET is ADOPTED (no process handle).
// A server switch must reuse it over the pipe -- it used to kill it and start
// a second session.
func TestDeployReusesAdoptedET(t *testing.T) {
	rd := withChat(t, ChatConfig{}) // live instance with a pipe the test reads
	q3 := fakeQ3Server(t)
	st.mu.Lock()
	oldAdopted, oldCmd := st.adopted, st.etCmd
	st.adopted, st.etCmd = true, nil
	st.mu.Unlock()
	t.Cleanup(func() {
		st.mu.Lock()
		st.adopted, st.etCmd = oldAdopted, oldCmd
		st.mu.Unlock()
	})
	got, err := deploy([]string{q3}, "", "")
	if err != nil || got != q3 {
		t.Fatalf("deploy: %q %v", got, err)
	}
	line := make(chan string, 1)
	go func() { l, _ := rd.ReadString('\n'); line <- l }()
	select {
	case l := <-line:
		if !strings.Contains(l, `;connect `+q3+`"`) || !strings.Contains(l, `password \"\"`) {
			t.Fatalf("pipe got %q, want a pipeline connect", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no pipeline connect: the adopted ET was not reused")
	}
	st.mu.Lock()
	reused := st.adopted && st.etCmd == nil
	st.mu.Unlock()
	if !reused {
		t.Fatal("the adopted ET was replaced by a new process")
	}
	bgWG.Wait() // live-state save / overlay run in the background: finish before globals are restored
}

// Every ET process that belongs to neither instance is a stray and is killed
// before a spawn; the other instance's ET survives.
func TestEnsureSingleETKillsStrays(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	// a copy of sleep under a unique name plays "ET"
	fake := filepath.Join(t.TempDir(), "wtvfakeet")
	b, _ := os.ReadFile(sleep)
	if err := os.WriteFile(fake, b, 0755); err != nil {
		t.Fatal(err)
	}
	oldName, oldRp := cfg.EtExeName, rp
	cfg.EtExeName = "wtvfakeet"
	other := exec.Command(fake, "30") // the replay instance's ET: must survive
	stray := exec.Command(fake, "30") // started by hand: must die
	for _, c := range []*exec.Cmd{other, stray} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer c.Process.Kill()
	}
	rp = &instance{name: "replay", pipeAddr: "127.0.0.1:1", etCmd: other}
	t.Cleanup(func() { cfg.EtExeName, rp = oldName, oldRp })

	ensureSingleET(&instance{name: "live", pipeAddr: "127.0.0.1:1"})

	done := make(chan struct{})
	go func() { _ = stray.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stray ET still running")
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(other.Process.Pid)); err != nil {
		t.Fatal("the other instance's ET was killed")
	}
}
