package main

import (
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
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
