package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"
)

// Telemetry: last known client status via the pipeline.
type Telemetry struct {
	State     string `json:"state"`  // active|connecting|downloading|loading|disconnected
	Server    string `json:"server"` // ip:port
	Map       string `json:"map"`
	Following string `json:"following"`
	FPS       int    `json:"fps"`
	Percent   int    `json:"percent"` // download progress
	Reason    string `json:"reason"`  // disconnect reason

	// real follow state from the engine snapshot (nil = client too old)
	FollowSlot *int `json:"following_slot,omitempty"`

	// Speclock: bitmask of the teams locked from spectators (1 = axis,
	// 2 = allies) while the camera is in free cam; the client sends it only
	// when > 0. Limbo: the followed player is in limbo, so the picture shows
	// a teammate (following_slot != the target is then no failed follow).
	Speclock int  `json:"speclock,omitempty"`
	Limbo    bool `json:"limbo,omitempty"`
}

type pipePlayer struct {
	Slot int    `json:"slot"`
	Name string `json:"name"`
	Team int    `json:"team"` // 1=axis 2=allies 3=spectator
	// Bot: the player's configstring carries the "skill" key (bots only).
	// Absent on old clients and for humans.
	Bot bool `json:"bot,omitempty"`
}

// playersReply is the answer to a players query. reliable is false when the
// client could not anchor the slot numbers (they may be shifted); old clients
// do not send the field and count as reliable.
type playersReply struct {
	players  []pipePlayer
	reliable bool
}

type pipeMsg struct {
	Ev      string       `json:"ev,omitempty"`
	Cmd     string       `json:"cmd,omitempty"`
	Line    string       `json:"line,omitempty"`
	Token   string       `json:"token,omitempty"`
	Proto   int          `json:"proto,omitempty"`
	Id      int          `json:"id,omitempty"`
	Version string       `json:"version,omitempty"`
	What    string       `json:"what,omitempty"`
	Caps    []string     `json:"caps,omitempty"`
	Players []pipePlayer `json:"players,omitempty"`

	// action events
	Kind     string `json:"kind,omitempty"`
	SvTime   int    `json:"svtime,omitempty"`
	Attacker string `json:"attacker,omitempty"`
	Victim   string `json:"victim,omitempty"`
	Weapon   string `json:"weapon,omitempty"`
	Text     string `json:"text,omitempty"`
	Name     string `json:"name,omitempty"` // chat: sender's raw name
	Team     bool   `json:"team,omitempty"` // chat: team chat
	Self     bool   `json:"self,omitempty"` // chat: said by this client
	// chat: a whisper / private message (never public), and a viewer line
	// from an ET:Legacy TV server (client -1, name taken from the text)
	Private bool `json:"private,omitempty"`
	TV      bool `json:"tv,omitempty"`
	// kill: attacker and victim are on the same team
	TeamKill bool `json:"team_kill,omitempty"`
	// reply: false when the slot numbers may be shifted (nil = old client)
	SlotsReliable *bool  `json:"slots_reliable,omitempty"`
	File          string `json:"file,omitempty"`
	// absolute client numbers the client resolves for kills; nil for events
	// (selfkill omits attacker_slot) that carry no such slot.
	AttackerSlot *int `json:"attacker_slot,omitempty"`
	VictimSlot   *int `json:"victim_slot,omitempty"`

	Telemetry
}

/* ---------------- hang-proof pipe connection ----------------
 *
 * The ET client services its control socket from its frame loop and sends a
 * status line every 5 s (cl_wtvcontrol.c WTV_STATUS_MS). When ET hangs, its
 * port stays open and the kernel keeps ACKing, so nothing at the TCP level ever
 * fails -- the agent used to block on that socket (reads with no deadline,
 * writes under st.mu) and with it the watchdog, the director and HTTP. Now:
 *
 *  - every write goes through a bounded queue drained by ONE writer goroutine
 *    with a per-write deadline (pipe_timeout_sec), so no caller -- above all no
 *    holder of in.mu -- ever touches the socket;
 *  - the reader runs on deadlines: tele_timeout_sec without a single line means
 *    the frame loop is dead;
 *  - a write timeout, a full queue or reader silence marks the client HUNG:
 *    the connection is closed, ET is killed and the watchdog relaunches it.
 *  - TCP keepalive (pipe_keepalive_sec) reaps connections whose peer vanished. */

const (
	pipeQueueLen  = 64              // exec/query lines buffered for the writer
	pipeMaxLine   = 64 * 1024       // same limit the old bufio.Scanner had
	pipeReadTick  = 5 * time.Second // reader wakes at least this often (heartbeat)
	pipeDialAfter = 2 * time.Second
)

func pipeTimeout() time.Duration {
	if cfg.PipeTimeoutSec <= 0 {
		return 5 * time.Second
	}
	return time.Duration(cfg.PipeTimeoutSec) * time.Second
}

func pipeSilenceLimit() time.Duration {
	if cfg.TeleTimeoutSec <= 0 {
		return 30 * time.Second
	}
	return time.Duration(cfg.TeleTimeoutSec) * time.Second
}

func dialPipe(addr string) (net.Conn, error) {
	ka := time.Duration(cfg.PipeKeepAliveSec) * time.Second
	if ka <= 0 {
		ka = 15 * time.Second
	}
	d := net.Dialer{Timeout: 2 * time.Second, KeepAlive: ka}
	return d.Dial("tcp", addr)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// pipeConn is one control connection to an ET client.
type pipeConn struct {
	conn    net.Conn
	out     chan []byte
	done    chan struct{}
	once    sync.Once
	timeout time.Duration
	onHung  func(reason string) // run on its own goroutine, never under a lock
}

func newPipeConn(conn net.Conn, timeout time.Duration, onHung func(string)) *pipeConn {
	p := &pipeConn{
		conn:    conn,
		out:     make(chan []byte, pipeQueueLen),
		done:    make(chan struct{}),
		timeout: timeout,
		onHung:  onHung,
	}
	goGuarded("pipe-writer", p.writer)
	return p
}

// send queues one message. Never blocks: safe under any lock. A full queue
// means the writer is stuck on a client that stopped reading -> hung.
func (p *pipeConn) send(m pipeMsg) bool {
	b, err := json.Marshal(m)
	if err != nil {
		return false
	}
	b = append(b, '\n')
	select {
	case <-p.done:
		return false
	default:
	}
	select {
	case p.out <- b:
		return true
	default:
		p.fail(true, "send queue full -- client stopped reading")
		return false
	}
}

func (p *pipeConn) writer() {
	for {
		select {
		case <-p.done:
			return
		case b := <-p.out:
			_ = p.conn.SetWriteDeadline(time.Now().Add(p.timeout))
			if _, err := p.conn.Write(b); err != nil {
				p.fail(isTimeout(err), fmt.Sprintf("write: %v", err))
				return
			}
		}
	}
}

// fail closes the connection exactly once. hung=true (a timeout: the client is
// there but not servicing its socket) additionally reports it via onHung.
// Closing the socket also unblocks a Write/Read stuck in the OS.
func (p *pipeConn) fail(hung bool, reason string) {
	p.once.Do(func() {
		close(p.done)
		_ = p.conn.Close()
		if hung && p.onHung != nil {
			goBackground("pipe-hung", func() { p.onHung(reason) })
		}
	})
}

func (p *pipeConn) close() { p.fail(false, "") }

func (p *pipeConn) isClosed() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// pipeLoop keeps a connection to this instance's control socket.
// Reconnects forever; marks pipeUp/lastEvent in the instance state. Only the
// live instance (feedEvents) forwards actions/demos to the event feed and only
// the directed instance resets the director on map change -- so the replay
// instance's re-played demos never pollute the live timeline or camera.
func (in *instance) pipeLoop() {
	if in.pipeAddr == "" {
		log.Printf("pipeline[%s]: disabled (pipe addr empty)", in.name)
		return
	}
	hbName := "pipeline-" + in.name
	refused := 0
	for {
		select {
		case <-in.stopPipe: // nil channel in production: never ready
			hb.forget(hbName)
			return
		default:
		}
		hb.beat(hbName)
		in.mu.Lock()
		// dial when we launched ET (etCmd) OR when we adopted an already-running
		// ET across a restart (adopted) -- otherwise the broadcast would be
		// stranded with no pipeline after an agent restart.
		running := in.etCmd != nil || in.adopted
		in.mu.Unlock()
		if !running {
			refused = 0
			time.Sleep(pipeDialAfter)
			continue
		}
		conn, err := dialPipe(in.pipeAddr)
		if err != nil {
			refused = 0
			time.Sleep(3 * time.Second)
			continue
		}
		log.Printf("pipeline[%s]: connected to client", in.name)
		pc := newPipeConn(conn, pipeTimeout(), in.onPipeHung)
		in.mu.Lock()
		in.pipe = pc
		in.pipeUp = true
		in.lastEvent = time.Now()
		in.mu.Unlock()

		pc.send(pipeHello())
		helloAt := time.Now()
		why := in.readPipe(pc, hbName)
		pc.close()
		// a WolfTV 1.6 client closes a connection with a wrong pipe token at
		// once, without a word: an ET started with another token (pipe-token
		// lost or replaced) can never be driven -- restart it with ours. Only
		// an ET we adopted can hold another token (one we started has ours),
		// and only an instant close counts: a local program connecting to the
		// port pushes our connection out of the client's waiting slot too,
		// and must never get the stream restarted that way
		in.mu.Lock()
		adopted := in.adopted
		in.mu.Unlock()
		if why == pipeRefused && adopted && time.Since(helloAt) < 1500*time.Millisecond {
			refused++
		} else {
			refused = 0
		}
		if refused >= 3 {
			refused = 0
			log.Printf("pipeline[%s]: the client refuses the agent's pipe token -- restarting that ET", in.name)
			in.mu.Lock()
			in.pipeUp = false
			in.mu.Unlock()
			in.killHung()
			kickWatchdog()
		}

		in.mu.Lock()
		if in.pipe == pc {
			in.pipe = nil
			in.pipeUp = false
		}
		in.pending = nil // waiters time out on their own
		in.mu.Unlock()
		log.Printf("pipeline[%s]: connection lost (%s)", in.name, why)
		time.Sleep(pipeDialAfter)
	}
}

// pipeRefused: the client closed the connection before sending anything.
const pipeRefused = "closed without a word"

// readPipe reads lines until the connection fails, returning why. It never
// blocks longer than pipeReadTick, so the heartbeat keeps beating and a client
// silent for the tele timeout is declared hung right here -- not up to a
// watchdog interval later, and independent of any lock.
func (in *instance) readPipe(pc *pipeConn, hbName string) string {
	r := bufio.NewReaderSize(pc.conn, 64*1024)
	var line []byte
	lastRx := time.Now()
	got := false
	for {
		hb.beat(hbName)
		silence := pipeSilenceLimit()
		wake := lastRx.Add(silence)
		if t := time.Now().Add(pipeReadTick); t.Before(wake) {
			wake = t
		}
		_ = pc.conn.SetReadDeadline(wake)
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			line = append(line, frag...)
			lastRx = time.Now()
			got = true
		}
		switch {
		case err == nil:
			in.handlePipeLine(bytes.TrimRight(line, "\r\n"))
			line = line[:0]
		case errors.Is(err, bufio.ErrBufferFull):
			if len(line) > pipeMaxLine {
				return "line too long"
			}
		case isTimeout(err):
			if pc.isClosed() {
				return "closed after a failed write"
			}
			if s := time.Since(lastRx); s >= silence {
				pc.fail(true, fmt.Sprintf("no data for %v", s.Round(time.Second)))
				return "client silent -- hung"
			}
		default:
			if pc.isClosed() {
				return "closed after a failed write"
			}
			if !got {
				return pipeRefused // closed before saying anything: the client refused our hello
			}
			return err.Error()
		}
	}
}

// onPipeHung runs (on its own goroutine) when a connection timed out: the
// client is alive enough to hold its port but no longer services it. Kill ET
// and let the watchdog relaunch it right away.
func (in *instance) onPipeHung(reason string) {
	in.mu.Lock()
	in.hungCount++
	in.lastHungAt = time.Now()
	in.lastHungReason = reason
	in.mu.Unlock()
	log.Printf("pipeline[%s]: client HUNG (%s) -- killing ET for a clean relaunch", in.name, reason)
	if in == st {
		alertEvent("hang", "ET client hung ("+reason+") — killed, watchdog relaunches it")
	} else {
		stats.add("hang-" + in.name)
	}
	in.killHung()
	if in == st {
		kickWatchdog()
	}
}

// handlePipeLine applies one JSON line from the client to the instance state.
func (in *instance) handlePipeLine(line []byte) {
	var m pipeMsg
	if err := json.Unmarshal(line, &m); err != nil {
		return
	}
	var (
		twCall                   bool
		twState, twMap, twServer string
	)
	in.mu.Lock()
	in.lastEvent = time.Now()
	switch m.Ev {
	case "hello":
		in.pipeCaps = map[string]bool{}
		for _, c := range m.Caps {
			in.pipeCaps[c] = true
		}
		in.clientVersion = m.Version
		log.Printf("pipeline[%s]: client hello, %s proto %d caps %v",
			in.name, m.Version, m.Proto, m.Caps)
		if line := in.pendingConnect; line != "" {
			in.pendingConnect = ""
			if in.pipeExecLocked(line) {
				log.Printf("pipeline[%s]: joining the password-protected server", in.name)
			}
		}
	case "action":
		if in.feedEvents {
			// Capture the camera context at the instant the action lands:
			// who the (live, directed) instance is following right now. A
			// demo can only replay a highlight if the camera was on the
			// player who made it, so this is what decides replayable. in ==
			// st here (only the directed live instance feeds events) and
			// in.mu is held, so curTarget/curTargetSlot are consistent.
			aslot := -1
			if m.AttackerSlot != nil {
				aslot = *m.AttackerSlot
			}
			feed.addAction(ActionEvent{
				Kind: m.Kind, SvTime: m.SvTime, Attacker: m.Attacker,
				Victim: m.Victim, Weapon: m.Weapon, Text: m.Text,
				AttackerSlot: aslot, TeamKill: m.TeamKill,
				Followed: in.curTarget, FollowedSlot: in.curTargetSlot,
				Server: in.currentServer, Map: in.tele.Map,
			})
		}
	case "chat":
		// game chat (WolfTV client 1.4.0+): only the live, directed
		// instance -- the replay instance plays old demos.
		if in.feedEvents {
			onGameChatLocked(gameChat{raw: m.Text, name: m.Name, team: m.Team, self: m.Self,
				private: m.Private, tv: m.TV}, in.currentServer)
		}
	case "evscan":
		// diagnostic: raw entity-event scan (cl_wtvEventScan 1).
		// parse separately, store in a ring for /events.
		if in.feedEvents {
			var e struct {
				EType  int `json:"etype"`
				Event  int `json:"event"`
				OEN    int `json:"oen"`
				OEN2   int `json:"oen2"`
				EParm  int `json:"eparm"`
				SvTime int `json:"svtime"`
			}
			if json.Unmarshal(line, &e) == nil {
				feed.addScan(map[string]any{
					"etype": e.EType, "event": e.Event,
					"oen": e.OEN, "oen2": e.OEN2, "eparm": e.EParm,
					"svtime": e.SvTime,
				})
			}
		}
	case "demo":
		// parse demo events separately: they reuse the "state" json
		// key (start/stop) which collides with the telemetry state,
		// and carry seg_start_svtime/seg_end_svtime plus the "mod"
		// (fs_game) that recorded the demo -- only that mod can play
		// it back, so the replay instance is launched with it.
		if in.feedEvents {
			var d struct {
				State   string `json:"state"`
				File    string `json:"file"`
				Path    string `json:"path"`
				Mod     string `json:"mod"`
				Map     string `json:"map"`
				StartSv int    `json:"seg_start_svtime"`
				EndSv   int    `json:"seg_end_svtime"`
			}
			if json.Unmarshal(line, &d) == nil {
				if d.State == "start" || d.State == "segment" {
					feed.addSegment(DemoSegment{File: d.File, Path: d.Path,
						Mod: d.Mod, Map: d.Map, StartSv: d.StartSv})
					log.Printf("demo: segment start %s (mod %q, svtime %d)", d.File, d.Mod, d.StartSv)
				} else if d.State == "stop" || d.State == "stopped" {
					feed.closeSegment(d.File, d.EndSv)
					log.Printf("demo: segment stop %s (svtime %d)", d.File, d.EndSv)
				}
			}
		}
	case "reply":
		if ch, ok := in.pending[m.Id]; ok {
			delete(in.pending, m.Id)
			reliable := m.SlotsReliable == nil || *m.SlotsReliable
			if in == st {
				in.slotsUnreliable = !reliable
			}
			select {
			case ch <- playersReply{m.Players, reliable}:
			default:
			}
		}
	case "status", "state", "mapchange", "download", "disconnect":
		wasDisconnected := in.tele.State == "disconnected"
		// "was connected" means we had a real, non-disconnected state
		// before. The empty initial state ("") is NOT connected: the
		// replay instance never joins a server, so its very first status
		// is state=disconnected -- that is normal idle, not a drop, and
		// must not be logged as a "client disconnect:" with empty reason.
		wasConnected := in.tele.State != "" && in.tele.State != "disconnected"
		// map change: server-side follow is lost -> reset director
		// so it re-specs and re-follows within seconds
		if m.Ev == "mapchange" ||
			(m.Map != "" && in.tele.Map != "" && m.Map != in.tele.Map) {
			in.speclockSeen = 0 // speclock is per map
			if in.directs {
				resetDirectorLocked()
				log.Println("pipeline: map change ->", m.Map, "(director reset)")
			}
		}
		if m.State != "" {
			in.tele.State = m.State
		}
		if m.Server != "" {
			in.tele.Server = m.Server
			// an adopted instance has no currentServer yet -- learn it
			// from telemetry so the director's getstatus lookups work.
			if in.adopted && in.currentServer == "" {
				in.currentServer = m.Server
			}
		}
		if m.Map != "" {
			in.tele.Map = m.Map
		}
		if m.FollowSlot != nil {
			in.tele.FollowSlot = m.FollowSlot
		}
		if m.Following != "" {
			in.tele.Following = m.Following
		}
		if m.FPS > 0 {
			in.tele.FPS = m.FPS
		}
		if m.Ev == "status" || m.Ev == "state" {
			// both are only sent when set: a status line without them clears them
			in.tele.Speclock, in.tele.Limbo = m.Speclock, m.Limbo
			if m.Speclock > 0 && m.Speclock&^in.speclockSeen != 0 {
				log.Printf("pipeline[%s]: speclock %s -- leaving that team out of the pick until the map changes",
					in.name, speclockTeams(m.Speclock))
				if in.directs {
					in.nextSwitch = time.Now() // free cam on a black screen: re-pick now
				}
			}
			in.speclockSeen |= m.Speclock & 3
		}
		in.tele.Percent = m.Percent
		if m.Ev == "disconnect" || m.State == "disconnected" {
			in.speclockSeen = 0
			in.tele.State = "disconnected"
			// keep the first reason: a drop sends "Server Disconnected -
			// <reason>" and then a second disconnect with "" from
			// CL_Disconnect, which must not wipe it before the angle
			// loop reads it (per-IP refusal, angles.go)
			if m.Reason != "" || !wasDisconnected {
				in.tele.Reason = m.Reason
			}
			if !wasDisconnected {
				in.discSince = time.Now() // start timer on TRANSITION only
				// A genuine drop is an explicit disconnect event or a
				// transition INTO disconnected from a connected state.
				// The idle replay instance reporting disconnected from
				// its initial "" is neither -- it never joins a server --
				// so that is not logged as a "client disconnect:" with an
				// empty reason. The watchdog timer (live only) is unchanged.
				if m.Ev == "disconnect" || wasConnected {
					log.Printf("pipeline[%s]: client disconnect: %s", in.name, m.Reason)
				}
			}
		} else if in.tele.State != "disconnected" {
			in.discSince = time.Time{} // recovered -> clear timer
		}
		// Twitch: refresh the channel title once the LIVE instance has
		// settled on a map. twitchOnTelemetry dedupes on (map, server), so
		// this only acts on an actual switch/map change, never per tick.
		if in.directs {
			twState, twMap, twServer, twCall = in.tele.State, in.tele.Map, in.currentServer, true
		}
	}
	in.mu.Unlock()
	// Twitch takes its own lock (held across Helix HTTP) -- never under in.mu.
	if twCall {
		twitchOnTelemetry(twState, twMap, twServer)
	}
}

// queryPlayers asks the client for the gamestate player list (slot/name/team).
// Returns ok=false when the client lacks the "query" capability or does not
// answer within timeout. The request is queued (never written under st.mu)
// and the wait happens without any lock. A missed reply is NOT a hang verdict
// by itself: the client's frame loop legitimately stalls for seconds during a
// map load; a real hang is caught by the reader's silence limit / the write
// deadline.
func queryPlayers(timeout time.Duration) ([]pipePlayer, bool) {
	pl, _, ok := queryPlayersSlots(timeout)
	return pl, ok
}

// queryPlayersSlots is queryPlayers plus the client's slots_reliable: with
// false, a slot number may point at the wrong player -- follow by name then.
func queryPlayersSlots(timeout time.Duration) ([]pipePlayer, bool, bool) {
	st.mu.Lock()
	if !st.pipeUp || st.pipe == nil || !st.pipeCaps["query"] {
		st.mu.Unlock()
		return nil, false, false
	}
	st.reqID++
	id := st.reqID
	ch := make(chan playersReply, 1)
	if st.pending == nil {
		st.pending = map[int]chan playersReply{}
	}
	st.pending[id] = ch
	pc := st.pipe
	st.mu.Unlock()

	drop := func() {
		st.mu.Lock()
		delete(st.pending, id)
		st.mu.Unlock()
	}
	if !pc.send(pipeMsg{Cmd: "query", Id: id, What: "players"}) {
		drop()
		return nil, false, false
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.players, r.reliable, true
	case <-t.C:
		drop()
		return nil, false, false
	}
}

// pipeExecLocked queues a console command for this instance's client. Caller
// must hold in.mu; it never blocks (see pipeConn.send).
func (in *instance) pipeExecLocked(line string) bool {
	if !in.pipeUp || in.pipe == nil {
		return false
	}
	return in.pipe.send(pipeMsg{Cmd: "exec", Line: line})
}
