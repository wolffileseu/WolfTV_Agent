package main

import (
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var rng = rand.New(rand.NewSource(time.Now().UnixNano()))

/* ---------------- ET process ---------------- */

// spawn starts an ET process with the given args and tracks its lifecycle in
// the instance. Shared by the live and replay instances. Caller must hold in.mu;
// it is released while leftovers and strays are cleared (ensureSingleET).
// spawnMu: one ET start at a time across live, replay and angles. The stray
// sweep (ensureSingleET) lists every ET process; an ET another goroutine
// starts between its "keep" list and that listing would be killed as a stray.
var spawnMu sync.Mutex

func (in *instance) spawn(args []string) error {
	in.mu.Unlock()
	spawnMu.Lock()
	released, relocked := false, false
	defer func() {
		if !released { // a panic in the sweep or the command setup
			spawnMu.Unlock()
			if !relocked {
				in.mu.Lock() // the caller unlocks it (often deferred)
			}
		}
	}()
	ensureSingleET(in)
	sndEnv, sndArgs := etSoundEnv(in == st) // ffmpeg mode: live ET into our sound card
	in.mu.Lock()
	relocked = true
	cmd := etCommand(append(append([]string(nil), args...), sndArgs...)) // through vglrun when ET renders on the GPU
	cmd.Dir = filepath.Dir(cfg.EtPath)
	if len(sndEnv) > 0 {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, sndEnv...)
	}
	err := cmd.Start()
	spawnMu.Unlock()
	released = true
	if err != nil {
		return err
	}
	in.etCmd = cmd
	in.adopted = false               // we now manage a real child process, not an adopted one
	in.restartDeadline = time.Time{} // no handoff grace for a freshly spawned instance
	in.startedAt = time.Now()
	done := make(chan struct{})
	in.etDone = done
	goGuarded("et-wait-"+in.name, func() {
		_ = cmd.Wait()
		close(done)
		in.mu.Lock()
		if in.etCmd == cmd {
			in.etCmd = nil
			log.Printf("et[%s]: process exited", in.name)
		}
		in.mu.Unlock()
	})
	return nil
}

// runningLocked: the instance has an ET -- spawned by us or adopted from a
// previous agent. Caller holds in.mu.
func (in *instance) runningLocked() bool { return in.etCmd != nil || in.adopted }

func startET(server, password string) error {
	args := stripArg(stripArg(withResolution(cfg.EtArgs, cfg.Resolution), "+password"), "+connect")
	st.pendingConnect = ""
	switch {
	case password != "" && cfg.PipeAddr != "":
		st.pendingConnect = connectLine(server, password) // joins when the pipe is up
	case password != "":
		args = append(args, "+password", password, "+connect", server) // no pipe: the only way
	default:
		args = append(args, "+connect", server)
	}
	if err := st.spawn(args); err != nil {
		return err
	}
	st.currentServer = server
	st.nameFails = 0
	resetDirectorLocked()
	return nil
}

/* kill: graceful first (pipeline "quit", up to 5s), hard kill as fallback.
 * Avoids ET:Legacy's "crashed last time" dialog which would block the next
 * automated start. Caller must hold in.mu; the lock is released while waiting
 * for the clean exit and around the external kill command, so a slow exit or a
 * wedged taskkill never pins in.mu.
 *
 * MULTI-INSTANCE SAFETY: the kill is by PID only. The old name-based
 * `taskkill /IM <exe>` sweep would kill BOTH ET processes (live and replay
 * share the executable name), so it is used only in single-instance mode --
 * and for an ADOPTED live ET, which has no PID: there the sweep spares the
 * replay instance's PID. (It used to be a silent no-op with replay enabled, so
 * the relaunch spawned a second ET next to the hung one still holding the
 * pipe port.) */
func (in *instance) kill() {
	if (in.etCmd != nil || in.adopted) && in.pipeUp && in.pipeExecLocked("quit") {
		log.Printf("et[%s]: sent quit, waiting for clean exit", in.name)
		in.waitExitLocked(5 * time.Second)
	}
	if in.etCmd != nil && in.etCmd.Process != nil {
		_ = in.etCmd.Process.Kill()
		in.etCmd = nil
	}
	switch {
	case in.adopted:
		in.adopted = false
		in.mu.Unlock()
		in.killAdopted()
		in.mu.Lock()
	case !cfg.ReplayEnabled && in == st:
		in.mu.Unlock()
		killLiveETHard()
		in.mu.Lock()
	}
}

// waitExitLocked waits (in.mu released) up to d for the process to exit after
// a quit: via its wait channel when we spawned it, via the pipe dropping when
// it was adopted. Caller holds in.mu; it is held again on return.
func (in *instance) waitExitLocked(d time.Duration) {
	done := in.etDone
	spawned := in.etCmd != nil
	in.mu.Unlock()
	defer in.mu.Lock()
	if spawned && done != nil {
		select {
		case <-done:
			log.Printf("et[%s]: exited cleanly", in.name)
		case <-time.After(d):
			log.Printf("et[%s]: quit timeout -> hard kill", in.name)
		}
		return
	}
	for deadline := time.Now().Add(d); time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
		in.mu.Lock()
		up := in.pipeUp
		in.mu.Unlock()
		if !up {
			log.Printf("et[%s]: exited cleanly", in.name)
			return
		}
	}
	log.Printf("et[%s]: quit timeout -> hard kill", in.name)
}

// killAdoptedLiveET kills the adopted live ET by the PID on its pipe port
// (name sweep sparing the replay PID only as a fallback). The caller must not
// hold st.mu or rp.mu (rp.mu is taken briefly to read the replay PID).
func killAdoptedLiveET() { killLiveETHard() }

// killAdopted kills an adopted ET that has no child handle: the live one as
// above, any other instance (camera angle) only by the PID on its own pipe
// port -- never by a name sweep, which would hit the live ET.
func (in *instance) killAdopted() {
	if in == st {
		killAdoptedLiveET()
		return
	}
	killPipeOwner(in.pipeAddr, in.name)
}

// killHung hard-kills an ET whose client stopped servicing its pipe (no quit:
// it would never be read), then waits briefly for its pipe port to close so a
// relaunch does not race the dying process for the port. Holds deployMu so a
// deploy cannot spawn in the middle. Never called with in.mu held.
func (in *instance) killHung() {
	deployMu.Lock()
	defer deployMu.Unlock()
	in.mu.Lock()
	cmd := in.etCmd
	adopted := in.adopted
	in.etCmd = nil
	in.adopted = false
	if in != st {
		in.fsGame = "" // replay: next replay cold-starts with its demo's mod
	}
	in.mu.Unlock()
	switch {
	case cmd != nil && cmd.Process != nil:
		if err := cmd.Process.Kill(); err != nil {
			log.Printf("et[%s]: kill pid %d: %v", in.name, cmd.Process.Pid, err)
		} else {
			log.Printf("et[%s]: killed hung pid %d", in.name, cmd.Process.Pid)
		}
	case adopted:
		in.killAdopted()
	default:
		return // nothing we own is running
	}
	for deadline := time.Now().Add(hungPortWait); time.Now().Before(deadline); {
		if !pipeReachable(in.pipeAddr) {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	log.Printf("et[%s]: pipe %s still accepting after the kill (zombie in the OS?) -- relaunching anyway",
		in.name, in.pipeAddr)
}

// hungPortWait is how long killHung waits for a killed ET's pipe port to close.
var hungPortWait = 10 * time.Second

// deployMu serialises deploys and hung-kills, so two of them (an HTTP /switch
// and the watchdog) can never double-spawn. It is never taken while holding
// st.mu, and nothing holds it for longer than one bounded deploy.
var deployMu sync.Mutex

var errDeployBusy = errStr("another deploy is in progress")

/* deploy: switch to the best server from the list.
 * Uses the pipeline (connect command, no restart) when available,
 * falls back to kill+start. Caller must NOT hold st.mu: the server probe is
 * network I/O and runs with no lock held.
 *
 * PK3 cleanup opt-in (rotate_pk3_clear) forces the kill+start path even when
 * pipeline connect would otherwise work: the cleanup requires no file in the
 * shared homepath to be open, so ET (and any warm replay instance) must be
 * fully shut down before it runs. Sequence: kill both instances -> sweep ->
 * launch on the new server (ET re-downloads what it needs). */
func deploy(servers []string, password, overlayURL string) (string, error) {
	deployMu.Lock()
	defer deployMu.Unlock()
	return deployHeld(servers, password, overlayURL)
}

// tryDeploy is deploy for the watchdog: if another deploy is already running
// it returns errDeployBusy at once instead of waiting behind it.
func tryDeploy(servers []string, password, overlayURL string) (string, error) {
	if !deployMu.TryLock() {
		return "", errDeployBusy
	}
	defer deployMu.Unlock()
	return deployHeld(servers, password, overlayURL)
}

func deployHeld(servers []string, password, overlayURL string) (string, error) {
	target := pickServer(servers) // UDP probes: no lock held
	if target == "" {
		return "", errStr("no server from list reachable")
	}

	st.mu.Lock()
	st.servers = servers
	st.password = password
	if overlayURL != "" {
		st.overlayURL = overlayURL
	}
	// Rotation cleanup is only meaningful when we are actually switching from a
	// running ET (i.e. this IS a rotation, not a cold /start). If ET is not
	// running the pipeline-connect branch below is inert anyway and the normal
	// launch path handles it.
	// An ADOPTED ET (inherited across an agent restart / update) counts as
	// running: it is switched over the pipe like a spawned one, not killed.
	rotating := cfg.RotatePK3Clear && st.runningLocked()

	if !rotating && st.runningLocked() && st.pipeUp {
		if st.pipeExecLocked(connectLine(target, password)) {
			log.Println("deploy: pipeline connect ->", target)
			st.currentServer = target
			st.tele.State = "connecting" // expected brief disconnect follows
			st.discSince = time.Time{}
			resetDirectorLocked()
			persistLiveStateLocked() // an adopting agent must be able to relaunch this
			overlay := st.overlayURL // capture under lock, then hand to goroutine
			st.mu.Unlock()
			goBackground("overlay-set", func() { setOverlayURL(overlay) })
			return target, nil
		}
	}
	st.mu.Unlock()

	// Rotation with PK3 cleanup: stop the replay instance too so it does not
	// hold a demo file open under the shared homepath while we delete. Kills
	// are PID-only under multi-instance mode (see kill()), so this is safe.
	// replay.stop() may talk to OBS -- outside st.mu.
	if rotating && rp != nil {
		replay.stop() // abort any in-flight replay (no-op if idle)
		rp.mu.Lock()
		rp.kill()
		rp.fsGame = ""
		rp.mu.Unlock()
	}
	st.mu.Lock()
	st.kill()
	st.mu.Unlock()
	time.Sleep(1 * time.Second)
	if rotating {
		// ET is now fully closed on both instances -> safe to delete.
		rotationPK3Cleanup()
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	log.Println("deploy: (re)starting ET ->", target)
	if err := startET(target, password); err != nil {
		return "", err
	}
	persistLiveStateLocked()
	overlay := st.overlayURL
	goBackground("overlay-set", func() { setOverlayURL(overlay) })
	return target, nil
}

type errStr string

func (e errStr) Error() string { return string(e) }

/* ---------------- director (the brain) ---------------- */

func resetDirectorLocked() {
	st.curTargetSlot = -1
	st.followByName = false
	st.speclockSeen = 0 // new server or map: the client reports the lock again
	st.specSent = false
	st.activeSince = time.Time{}
	st.nextSwitch = time.Time{}
	st.curTarget = ""
}

// speclockedSlotLocked reports whether slot may belong to a team the live
// camera saw speclocked on this map: true when such a lock is active and the
// slot's team is locked or unknown (no fresh /players cache of this server).
// Caller holds st.mu; plCache is never held while st.mu is taken.
func speclockedSlotLocked(slot int) bool {
	locked := st.speclockSeen
	if locked == 0 {
		return false
	}
	plCache.Lock()
	defer plCache.Unlock()
	if plCache.server != st.currentServer || plCache.unreliable || time.Since(plCache.at) > playersMaxAge {
		return true
	}
	for _, p := range plCache.players {
		if p.Slot == slot {
			return p.Team != 1 && p.Team != 2 || locked&p.Team != 0
		}
	}
	return true
}

func scheduleNextLocked() {
	// read once: /reload may change them meanwhile (min > max must not panic)
	lo, hi := cfg.DirMinSec, cfg.DirMaxSec
	if lo < 1 {
		lo = 1
	}
	if hi < lo {
		hi = lo
	}
	d := lo + rng.Intn(hi-lo+1)
	st.nextSwitch = time.Now().Add(time.Duration(d) * time.Second)
}

// directorLoop drives spectating via the pipeline. 1s tick.
func directorLoop() {
	for {
		hb.beat("director")
		time.Sleep(1 * time.Second)
		st.mu.Lock()
		if !st.desired || !st.pipeUp || !st.runningLocked() {
			st.mu.Unlock()
			continue
		}
		if st.tele.State != "active" {
			resetDirectorLocked()
			st.mu.Unlock()
			continue
		}
		if st.activeSince.IsZero() {
			st.activeSince = time.Now()
		}
		// 1) go spectator once per map
		if !st.specSent {
			if time.Since(st.activeSince) > time.Duration(cfg.SpecDelaySec)*time.Second {
				for _, line := range specCommands() {
					st.pipeExecLocked(line)
				}
				for _, line := range cfg.PostConnectExec {
					st.pipeExecLocked(line)
					log.Println("director: post-connect exec:", maskSecrets(line))
				}
				st.specSent = true
				st.nextSwitch = time.Now().Add(3 * time.Second)
				log.Println("director: team spectator")
			}
			st.mu.Unlock()
			continue
		}
		// free-cam detection: client says "not following" although we set
		// a target (map change, target left, speclock...) -> re-pick soon.
		// Suppressed during a manual hold so a followed player's death/
		// respawn free-cam doesn't bounce the camera away.
		if fs := programFollowSlotLocked(); fs != nil && (st.curTargetSlot >= 0 || st.followByName) &&
			time.Now().After(st.manualUntil) {
			if *fs < 0 {
				if st.freeSince.IsZero() {
					st.freeSince = time.Now()
				} else if time.Since(st.freeSince) > 10*time.Second {
					log.Println("director: free cam detected -> picking new target")
					st.nextSwitch = time.Now()
					st.freeSince = time.Time{}
				}
			} else {
				st.freeSince = time.Time{}
			}
		}

		// spike override (Part 2): if a player is far hotter than everyone else
		// and the camera is not on them, cut early -- that is where the next
		// multikill is coming from. This overrides the dir_min_sec floor, but
		// only every spikeMinIntervalSec so a busy fight can't make it twitch.
		dc := dcfg.get()
		if leader, top, second := leaderByHeat(
			feed.heatBySlot(time.Now().UnixMilli(), dc.HeatWindowSec, dc.HeatHalfLifeSec)); leader >= 0 &&
			leader != st.curTargetSlot && top >= heatSpikeFloor && top >= dc.HeatSpikeFactor*second &&
			time.Since(st.lastSwitch) >= spikeMinIntervalSec*time.Second &&
			time.Now().After(st.manualUntil) &&
			// heat is by slot: no early cut on shifted slots or towards a
			// hot player the speclock keeps out of the pick
			!st.slotsUnreliable && !speclockedSlotLocked(leader) {
			if st.nextSwitch.After(time.Now()) {
				log.Printf("director: heat spike slot %d (%.2f vs %.2f) -> early switch", leader, top, second)
			}
			st.nextSwitch = time.Now()
		}

		// 2) camera switch due?
		if time.Now().Before(st.nextSwitch) {
			st.mu.Unlock()
			continue
		}
		server := st.currentServer
		current := st.curTarget
		curSlot := st.curTargetSlot
		locked := st.speclockSeen
		st.mu.Unlock()

		// fresh heat for the pick itself (the demo camera should already be on
		// the hottest player when the next highlight lands).
		heat := feed.heatBySlot(time.Now().UnixMilli(), dc.HeatWindowSec, dc.HeatHalfLifeSec)

		// preferred: exact player/team info straight from the client
		if players, reliable, qok := queryPlayersSlots(pipeTimeout()); qok {
			slot, raw, name, ping, found := pickFromQuery(players, cfg.WatchName, curSlot, server, heat, locked)
			st.mu.Lock()
			switch {
			case found && reliable:
				st.curTarget = name
				st.curTargetSlot = slot
				st.followByName = false
				st.lastSwitch = time.Now()
				// silEnT (and most mods) match "follow <slot>", NOT the name.
				// Slots are reliable since the client-side off-by-N fix.
				// With camera angles this is a hard cut (angles.go).
				cameraFollowLocked(slot, "director")
				log.Printf("director: follow slot %d %q (ping %d, heat %.2f)", slot, name, ping, heat[slot])
			case found:
				// slots_reliable false: the slot may be another player's.
				// Follow by name instead (ET 2.60 Cmd_Follow_f resolves a
				// name with ClientNumberFromString, enemy_territory_gpl
				// src/game/g_cmds.c L1246ff); no angle cut by slot.
				st.curTarget = name
				st.curTargetSlot = -1
				st.followByName = true // keeps the free-cam re-pick running
				st.lastSwitch = time.Now()
				programExecLocked(`follow "` + strings.ReplaceAll(raw, `"`, "") + `"`)
				log.Printf("director: follow %q by name (client slots unreliable, ping %d)", name, ping)
			default:
				log.Println("director: nobody playing (specs only) -> free cam")
			}
			scheduleNextLocked()
			st.mu.Unlock()
			continue
		}

		// fallback: getstatus-based guess (client without query capability)
		raw, ping, ok := chooseTarget(server, cfg.WatchName, current)

		st.mu.Lock()
		if ok {
			st.curTarget = cleanName(raw)
			st.lastSwitch = time.Now()
			programExecLocked(`follow "` + strings.ReplaceAll(raw, `"`, "") + `"`)
			log.Printf("director: follow %q (ping %d)", st.curTarget, ping)
		} else {
			programExecLocked("follownext")
			log.Println("director: follownext (status unavailable/empty)")
		}
		scheduleNextLocked()
		st.mu.Unlock()
	}
}

/* ---------------- watchdog ---------------- */

// adoptGraceSec is the ONLY time the watchdog is hands-off about ET liveness:
// the brief window after adopting a running ET (e.g. across a /restart) while
// its control pipe reattaches. After it expires the instance is watched exactly
// like a spawned one -- an adopted ET is never permanently unwatched again.
const adoptGraceSec = 15

type wdAction int

const (
	wdLeave    wdAction = iota // ET is alive (or in the restart grace) -- don't relaunch
	wdRelaunch                 // ET is dead and we know where to bring it back
	wdErrorLog                 // ET is dead and we CANNOT relaunch (loud, every cycle)
)

func (a wdAction) String() string {
	switch a {
	case wdRelaunch:
		return "relaunch"
	case wdErrorLog:
		return "error"
	default:
		return "leave"
	}
}

// watchdogAction is the core liveness decision, pure so it is exhaustively
// tested. It does NOT depend on spawned-vs-adopted: adoption only changes how
// etAlive is computed (see liveEtAlive), never whether the watchdog acts. The
// failure this fixes -- adopted + dead + server known -> silence -- is now
// exactly wdRelaunch; adopted + dead + server unknown is wdErrorLog, not
// silence.
func watchdogAction(etAlive, serverKnown, withinRestartGrace bool) wdAction {
	if etAlive {
		return wdLeave // never relaunch a live ET (no double-spawn)
	}
	if withinRestartGrace {
		return wdLeave // deliberate /restart handoff in progress -- give the pipe a moment
	}
	if serverKnown {
		return wdRelaunch // dead and we know the pool -> bring it back
	}
	return wdErrorLog // dead and no idea where -> alert loudly, do not go silent
}

// liveEtAlive reports whether the live ET is considered running. A spawned
// instance is alive while it holds a process handle (etCmd). An adopted instance
// has no handle, so it is judged by its control pipe: alive while the pipe is up
// or dropped only very recently (transient-drop tolerance = deadAfter).
func liveEtAlive(etCmdPresent, adopted, pipeUp bool, sinceLastEvent, deadAfter time.Duration) bool {
	if etCmdPresent {
		return true
	}
	if adopted {
		return pipeUp || sinceLastEvent <= deadAfter
	}
	return false
}

// wdKick wakes the watchdog immediately (e.g. right after a hung ET was
// killed) instead of waiting for the next watch_interval_sec.
var wdKick = make(chan struct{}, 1)

func kickWatchdog() {
	select {
	case wdKick <- struct{}{}:
	default:
	}
}

// wdTick is how often the watchdog wakes to beat its heartbeat; the checks
// themselves still run every watch_interval_sec (or on a kick).
const wdTick = 5 * time.Second

func watchdog() {
	next := time.Now().Add(time.Duration(cfg.WatchIntervalSec) * time.Second)
	for {
		hb.beat("watchdog")
		select {
		case <-wdKick:
		case <-time.After(wdTick):
			if time.Now().Before(next) {
				continue
			}
		}
		next = time.Now().Add(time.Duration(cfg.WatchIntervalSec) * time.Second)
		watchdogCycle()
	}
}

// wdRedeploy runs a (non-waiting) deploy for the watchdog; caller holds no lock.
func wdRedeploy(what string) {
	st.mu.Lock()
	servers, password := st.servers, st.password
	st.mu.Unlock()
	alertEvent("et-relaunch", "watchdog: "+what)
	if _, err := tryDeploy(servers, password, ""); err != nil {
		log.Printf("watchdog: %s failed: %v", what, err)
	}
}

// watchdogCycle is one watchdog pass. st.mu is only held to read/decide; every
// kill, deploy and network probe runs with no lock held.
func watchdogCycle() {
	st.mu.Lock()
	if !st.desired {
		st.mu.Unlock()
		return
	}
	// 1) liveness. A spawned instance is dead when its handle is gone; an
	// adopted one when its pipe has been down past the transient window.
	// Whichever it is, a dead live ET is ALWAYS acted on -- never left
	// silently unwatched (the overnight-outage bug).
	etAlive := liveEtAlive(st.etCmd != nil, st.adopted, st.pipeUp,
		time.Since(st.lastEvent), time.Duration(cfg.TeleTimeoutSec)*time.Second)
	withinGrace := !st.restartDeadline.IsZero() && time.Now().Before(st.restartDeadline)
	serverKnown := len(st.servers) > 0
	adopted := st.adopted

	switch watchdogAction(etAlive, serverKnown, withinGrace) {
	case wdErrorLog:
		st.mu.Unlock()
		// dead, adopted, and we lack a server pool to relaunch (no/empty
		// live-state.json). Loud, every cycle -- silence was the failure.
		log.Println("watchdog: adopted instance down and cannot relaunch -- " +
			"no server pool recovered (live-state.json missing or empty); " +
			"issue /start from the panel to restore the broadcast")
		return
	case wdRelaunch:
		st.mu.Unlock()
		// double-spawn guard: for an adopted instance, confirm ET is really
		// gone (a slow pipe reattach could otherwise trigger a second ET).
		if adopted && pipeReachable(cfg.PipeAddr) {
			log.Println("watchdog: adopted ET still answering its pipe -- not relaunching (pipe reattaching)")
			return
		}
		log.Println("watchdog: et dead -> relaunch")
		wdRedeploy("relaunch")
		return
	case wdLeave:
		if !etAlive {
			// dead but within the brief restart-handoff grace: wait for the
			// pipe to reattach, do not run the alive-instance checks yet.
			st.mu.Unlock()
			return
		}
		// alive -> fall through to the frozen/disconnected/reachability checks.
	}
	// 2) pipeline silent too long (client frozen). The pipe reader normally
	// catches this first (see readPipe); this is the backstop.
	if cfg.PipeAddr != "" && st.pipeUp &&
		time.Since(st.lastEvent) > time.Duration(cfg.TeleTimeoutSec)*time.Second {
		st.mu.Unlock()
		log.Println("watchdog: pipeline silent -> restart et")
		st.killHung()
		wdRedeploy("restart")
		return
	}
	// 3) telemetry says disconnected and it persisted (client reconnects
	//    on its own during a pipeline server switch -- give it 20s)
	if st.pipeUp && st.tele.State == "disconnected" &&
		!st.discSince.IsZero() && time.Since(st.discSince) > 20*time.Second {
		st.mu.Unlock()
		log.Println("watchdog: client disconnected -> redeploy")
		wdRedeploy("redeploy")
		return
	}
	server := st.currentServer
	pipeUp := st.pipeUp
	st.mu.Unlock()

	// Can't run the reachability check without knowing the server (a
	// just-adopted instance may not have learned it from telemetry yet).
	// Skip rather than misread "" as unreachable and needlessly redeploy.
	if server == "" {
		return
	}

	// 4+5) ONE status query (with retries against flood protection) used
	// for both the reachability check and the no-pipeline name check.
	var players []q3Player
	alive := false
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(1500 * time.Millisecond)
		}
		if p, ok := q3GetStatus(server); ok {
			players, alive = p, true
			break
		}
	}
	if !alive {
		log.Println("watchdog: server unreachable -> switching")
		wdRedeploy("switch")
		return
	}
	// legacy fallback without pipeline: our name in THIS player list?
	if !pipeUp && cfg.WatchName != "" {
		found := false
		want := strings.ToLower(cleanName(cfg.WatchName))
		for _, p := range players {
			if strings.Contains(strings.ToLower(cleanName(p.Name)), want) {
				found = true
				break
			}
		}
		st.mu.Lock()
		redeploy := false
		if found {
			st.nameFails = 0
		} else {
			st.nameFails++
			if st.nameFails >= cfg.WatchFailLimit && time.Since(st.startedAt) > 2*time.Minute {
				log.Printf("watchdog: %q missing %dx -> reconnect", cfg.WatchName, st.nameFails)
				redeploy = true
			}
		}
		st.mu.Unlock()
		if redeploy {
			wdRedeploy("reconnect")
		}
	}
}

// heatSpikeFloor is the minimum leader heat (~two fresh kills) before a spike
// can override the dir_min_sec camera floor; spikeMinIntervalSec bounds how
// often a spike may cut, so a busy fight does not make the camera twitch.
const (
	heatSpikeFloor      = 1.8
	spikeMinIntervalSec = 8
)

// heatForCands restricts a heat map to the candidate slots (so the leader used
// for the spike check is someone actually followable right now, not a player
// who has since left).
func heatForCands(heat map[int]float64, cands []pipePlayer) map[int]float64 {
	out := map[int]float64{}
	for _, p := range cands {
		if v, ok := heat[p.Slot]; ok {
			out[p.Slot] = v
		}
	}
	return out
}

// pickByHeat chooses the hottest candidate. Heat is primary; a human beats a bot
// only as a tiebreaker (tiny nudge), and the current slot is nudged down so an
// exact tie does not needlessly re-pick the same player. Pure and unit-tested.
func pickByHeat(cands []pipePlayer, heat map[int]float64, humanBySlot map[int]bool, curSlot int) (pipePlayer, bool) {
	if len(cands) == 0 {
		return pipePlayer{}, false
	}
	best := -1
	var bestScore float64
	for i, p := range cands {
		s := heat[p.Slot]
		if humanBySlot[p.Slot] {
			s += 1e-6
		}
		if p.Slot == curSlot {
			s -= 1e-9
		}
		if best < 0 || s > bestScore {
			best, bestScore = i, s
		}
	}
	return cands[best], true
}

// followCandidates: the players the camera may follow -- teams 1/2 only
// (never spectators), never ourselves, and nobody on a team that is locked
// from spectators (locked: 1 = axis, 2 = allies; a follow there is refused
// and a free spectator sees a black screen). Pure (tested).
func followCandidates(players []pipePlayer, self string, locked int) []pipePlayer {
	selfC := strings.ToLower(cleanName(self))
	var cands []pipePlayer
	for _, p := range players {
		if p.Team != 1 && p.Team != 2 {
			continue
		}
		if locked&p.Team != 0 { // team 1 = bit 1, team 2 = bit 2
			continue
		}
		if strings.ToLower(cleanName(p.Name)) == selfC {
			continue
		}
		cands = append(cands, p)
	}
	return cands
}

// humanSlots marks the candidates that are human. A client that reports bots
// ("bot":true) decides it; otherwise a getstatus ping > 0 means human (bots
// show ping 0). Bots are only ranked lower, never excluded: on a bot-only
// server they are all the action there is. Pure (tested).
func humanSlots(cands []pipePlayer, pings map[string]int) map[int]bool {
	botInfo := false
	for _, p := range cands {
		if p.Bot {
			botInfo = true
			break
		}
	}
	out := map[int]bool{}
	for _, p := range cands {
		if !p.Bot && (botInfo || pings[strings.ToLower(cleanName(p.Name))] > 0) {
			out[p.Slot] = true
		}
	}
	return out
}

// speclockTeams renders a speclock mask for the log.
func speclockTeams(mask int) string {
	switch mask & 3 {
	case 1:
		return "axis"
	case 2:
		return "allies"
	case 3:
		return "axis+allies"
	}
	return "none"
}

/* pickFromQuery selects a follow target from the client-provided player list
 * (followCandidates). The choice is weighted by heat (recent-kill activity) so
 * the camera sits on whoever is most likely to make the next highlight; humans
 * are preferred only as a tiebreaker. When nobody is hot (e.g. the opening of
 * a map) it falls back to the previous human-preferred random pick, which
 * spreads the camera around. */
func pickFromQuery(players []pipePlayer, self string, curSlot int, serverAddr string, heat map[int]float64, locked int) (int, string, string, int, bool) {
	cands := followCandidates(players, self, locked)
	if len(cands) == 0 {
		return 0, "", "", 0, false
	}
	pings := map[string]int{}
	if sp, alive := q3GetStatus(serverAddr); alive {
		for _, p := range sp {
			pings[strings.ToLower(cleanName(p.Name))] = p.Ping
		}
	}
	humanBySlot := humanSlots(cands, pings)

	var pick pipePlayer
	if _, top, _ := leaderByHeat(heatForCands(heat, cands)); top > 0 {
		// somebody is on the boil -> follow the heat.
		pick, _ = pickByHeat(cands, heat, humanBySlot, curSlot)
	} else {
		// quiet: prefer humans, pick at random, avoid repeating the current slot.
		pool := cands
		if cfg.PreferHumans && len(humanBySlot) > 0 {
			var humans []pipePlayer
			for _, p := range cands {
				if humanBySlot[p.Slot] {
					humans = append(humans, p)
				}
			}
			if len(humans) > 0 {
				pool = humans
			}
		}
		pick = pool[rng.Intn(len(pool))]
		if len(pool) > 1 {
			for guard := 0; guard < 8 && pick.Slot == curSlot; guard++ {
				pick = pool[rng.Intn(len(pool))]
			}
		}
	}
	name := cleanName(pick.Name)
	return pick.Slot, pick.Name, name, pings[strings.ToLower(name)], true
}
