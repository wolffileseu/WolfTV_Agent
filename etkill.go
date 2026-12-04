package main

/* Killing ET by PID, never by image name where it can be avoided.
 *
 * The live and the replay ET share one executable name, so a name sweep
 * (taskkill /IM, pkill -f) hits both. Every WolfTV client keeps its control
 * pipe listening for its whole life, so the process that listens on the pipe
 * port IS that instance -- also for an ET a previous agent started (adopted
 * live ET, orphaned replay ET after an update / restart). */

import (
	"bufio"
	"encoding/json"
	"log"
	"net"
	"os"
	"time"
)

// pipeOwnerPID returns the PID listening on a pipe address (0 = unknown).
func pipeOwnerPID(addr string) int {
	port, ok := portFromAddr(addr)
	if !ok {
		return 0
	}
	if pid := pidListeningOn(port); pid > 0 && pid != os.Getpid() {
		return pid
	}
	return 0
}

// killPipeOwner hard-kills the ET listening on addr. false: no owner found or
// the kill failed (the caller may fall back to a name sweep).
func killPipeOwner(addr, who string) bool {
	pid := pipeOwnerPID(addr)
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err == nil {
		err = p.Kill()
	}
	if err != nil {
		log.Printf("et[%s]: kill pid %d (owner of %s): %v", who, pid, addr, err)
		return false
	}
	log.Printf("et[%s]: killed pid %d (owner of pipe %s)", who, pid, addr)
	return true
}

// replayETPID is the replay instance's PID, spawned by us or found on its
// pipe port; 0 if there is none. Takes rp.mu briefly.
func replayETPID() int {
	if !cfg.ReplayEnabled || cfg.ReplayPipeAddr == "" {
		return 0
	}
	if rp != nil {
		rp.mu.Lock()
		cmd := rp.etCmd
		rp.mu.Unlock()
		if cmd != nil && cmd.Process != nil {
			return cmd.Process.Pid
		}
	}
	return pipeOwnerPID(cfg.ReplayPipeAddr)
}

// killLiveETHard kills the live ET without touching the replay instance: by
// the PID on its pipe port, else a name sweep that spares the replay PID.
func killLiveETHard() {
	if killPipeOwner(cfg.PipeAddr, "live") {
		return
	}
	if !pipeReachable(cfg.PipeAddr) {
		return // nothing listens on the live pipe: the live ET is already gone
	}
	if len(angleInstances()) > 0 {
		log.Printf("et[live]: PID of pipe %s unknown -- no name sweep while camera angles run (it would end them too)", cfg.PipeAddr)
		return
	}
	keep := replayETPID()
	log.Printf("et[live]: PID of pipe %s unknown -- name sweep sparing replay pid %d", cfg.PipeAddr, keep)
	if err := killProcessByNameExcept(cfg.EtExeName, keep); err != nil {
		log.Println("et[live]: kill by name:", err)
	}
}

// retireOrphanReplayET ends a replay ET a previous agent left running (update,
// restart, crash): we cannot drive an instance we did not spawn, and the next
// replay would otherwise start a second ET that cannot bind the pipe port.
// Polite first (quit over its pipe, no "crashed last time" dialog), then by
// PID. Never by name: that would take the live broadcast with it.
func retireOrphanReplayET() {
	addr := cfg.ReplayPipeAddr
	if !pipeReachable(addr) {
		return
	}
	log.Printf("replay: an ET from a previous agent still runs on %s -- closing it (live is not touched)", addr)
	// a replay that was on air when the old agent left would stay on screen:
	// nobody cuts back any more.
	if cfg.SceneReplay != "" && cfg.SceneLive != "" && currentScene() == cfg.SceneReplay {
		if err := setScene(cfg.SceneLive); err == nil {
			log.Println("replay: OBS was still on the replay scene -- cut back to live")
		}
	}
	if c, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		w := bufio.NewWriter(c)
		for _, m := range []pipeMsg{{Cmd: "hello", Proto: 1}, {Cmd: "exec", Line: "quit"}} {
			b, _ := json.Marshal(m)
			_, _ = w.Write(append(b, '\n'))
		}
		_ = w.Flush()
		_ = c.Close()
	}
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		if !pipeReachable(addr) {
			log.Println("replay: previous replay ET exited cleanly")
			return
		}
	}
	if !killPipeOwner(addr, "replay") {
		log.Printf("replay: could not identify the previous replay ET on %s -- the next replay may fail; close it by hand", addr)
	}
}

// killPID hard-kills one process (logged with why).
func killPID(pid int, who, why string) {
	p, err := os.FindProcess(pid)
	if err == nil {
		err = p.Kill()
	}
	if err != nil {
		log.Printf("et[%s]: kill pid %d (%s): %v", who, pid, why, err)
		return
	}
	log.Printf("et[%s]: killed pid %d (%s)", who, pid, why)
}

// ensureSingleET runs right before an instance spawns its ET: there must be
// exactly one live and at most one replay ET. Whatever still holds this
// instance's pipe port is a leftover (a responsive one would have been adopted
// or reused, not respawned), and every other ET process that belongs to
// neither instance -- started by hand, or left by an older agent -- is a
// stray. Both are killed by PID. The other instance's ET is never touched.
// Caller must not hold st.mu or rp.mu.
func ensureSingleET(in *instance) {
	if cfg.EtExeName == "" {
		return
	}
	if pid := pipeOwnerPID(in.pipeAddr); pid > 0 {
		killPID(pid, in.name, "still holds pipe "+in.pipeAddr+" -- leftover, a fresh ET starts")
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && pipeReachable(in.pipeAddr); {
			time.Sleep(250 * time.Millisecond)
		}
	}
	keep := map[int]bool{}
	for _, other := range append([]*instance{st, rp}, angleInstances()...) {
		if other == nil || other == in {
			continue
		}
		other.mu.Lock()
		if other.etCmd != nil && other.etCmd.Process != nil {
			keep[other.etCmd.Process.Pid] = true
		}
		other.mu.Unlock()
		if pid := pipeOwnerPID(other.pipeAddr); pid > 0 {
			keep[pid] = true
		}
	}
	if lateAdopting.Load() {
		return // the live ET may be running without an answering pipe yet: not a stray
	}
	for _, pid := range pidsByName(cfg.EtExeName) {
		if !keep[pid] {
			killPID(pid, in.name, "stray ET (not one of the agent's instances)")
		}
	}
}

// stopAllET ends both instances (polite quit first) and any stray ET. Used by
// an explicit /start: a manual start always begins from a clean slate.
func stopAllET() {
	for _, a := range angleInstances() {
		a.mu.Lock()
		a.desired = false
		a.kill()
		a.mu.Unlock()
	}
	if rp != nil {
		replay.stop()
		rp.mu.Lock()
		rp.kill()
		rp.fsGame = ""
		rp.mu.Unlock()
	}
	st.mu.Lock()
	st.kill()
	st.mu.Unlock()
	// an ET that got `quit` needs a moment to shut down: let it, so it is not
	// hard-killed mid-exit; whatever is left after that is killed by PID.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if len(pidsByName(cfg.EtExeName)) == 0 {
			break
		}
	}
	for _, pid := range pidsByName(cfg.EtExeName) {
		killPID(pid, "start", "manual start: clean slate")
	}
	time.Sleep(time.Second)
}
