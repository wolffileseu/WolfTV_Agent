package main

import (
	"strings"
	"testing"
	"time"
)

// Optional pipe fields from WolfTV clients newer than 1.7.3 / RTCW 1.0.3: private,
// tv, team_kill, bot, slots_reliable, speclock, limbo.

func drainTwitchOut() {
	for {
		select {
		case <-tchat.out:
		default:
			return
		}
	}
}

func TestPrivateChatNeverPublic(t *testing.T) {
	withChat(t, ChatConfig{ETToTwitch: true, ETServerToTwitch: true})
	drainTwitchOut()
	st.handlePipeLine([]byte(`{"ev":"chat","team":false,"client":3,"name":"^1Rambo","self":false,"private":true,"text":"^1Rambo^3 -> ^7WolfTV^7: (1 recipients): ^3secret^7","svtime":1}`))
	st.handlePipeLine([]byte(`{"ev":"chat","team":false,"client":-1,"name":"","self":false,"private":true,"text":"^7Rambo ^0-> ^7WolfTV ^0(^f1^0):^7","svtime":2}`))
	if msgs, _ := chat.since(0, 10); len(msgs) != 0 {
		t.Fatalf("private chat reached the web ring: %+v", msgs)
	}
	select {
	case l := <-tchat.out:
		t.Fatalf("private chat reached Twitch: %q", l)
	default:
	}
	// a public line still goes both ways
	st.handlePipeLine([]byte(`{"ev":"chat","team":false,"client":3,"name":"^1Rambo","self":false,"text":"^7^1Rambo^7: ^2gg","svtime":3}`))
	if msgs, _ := chat.since(0, 10); len(msgs) != 1 {
		t.Fatalf("public line missing: %+v", msgs)
	}
	select {
	case l := <-tchat.out:
		if !strings.Contains(l, "Rambo: gg") {
			t.Fatalf("twitch line %q", l)
		}
	default:
		t.Fatal("public line not sent to Twitch")
	}
}

func TestTVChatUsesTextName(t *testing.T) {
	withChat(t, ChatConfig{})
	st.handlePipeLine([]byte(`{"ev":"chat","team":false,"client":-1,"name":"^7Viewer","self":false,"tv":true,"text":"^1TV^7: ^7Viewer^7: ^2hello there","svtime":1}`))
	msgs, _ := chat.since(0, 10)
	if len(msgs) != 1 || msgs[0].Name != "^7Viewer" || msgs[0].Text != "^2hello there" || !msgs[0].TV {
		t.Fatalf("tv line: %+v", msgs)
	}
}

func TestStripTVPrefix(t *testing.T) {
	cases := map[string]string{
		"^1TV^7: ^7Viewer^7: ^2hi": "^7Viewer^7: ^2hi",
		"^7Rambo^7: ^2TV: on":      "^7Rambo^7: ^2TV: on", // not a TV prefix
		"no separator":             "no separator",
	}
	for in, want := range cases {
		if got := stripTVPrefix(in); got != want {
			t.Errorf("stripTVPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTeamKillNoHighlightNoHeat(t *testing.T) {
	f := newTestFeed()
	f.addAction(ActionEvent{Kind: "kill", SvTime: 1000, Attacker: "Rambo", AttackerSlot: 4, Victim: "Mate", TeamKill: true})
	f.addAction(ActionEvent{Kind: "kill", SvTime: 2000, Attacker: "Rambo", AttackerSlot: 4, Victim: "Mate2", TeamKill: true})
	if len(f.highlights) != 0 {
		t.Fatalf("team kills made a highlight: %+v", f.highlights)
	}
	if h := f.heatBySlot(time.Now().UnixMilli(), 60, 20); h[4] != 0 {
		t.Fatalf("team kills added heat: %v", h)
	}
	evs, _, _, _, _ := f.snapshot(0)
	if len(evs) != 2 || !evs[0].TeamKill {
		t.Fatalf("team kills must stay in the feed, marked: %+v", evs)
	}
	// a real kill after them is a single kill, not the third of a multikill
	f.addAction(ActionEvent{Kind: "kill", SvTime: 2500, Attacker: "Rambo", AttackerSlot: 4, Victim: "Enemy"})
	if len(f.highlights) != 0 {
		t.Fatalf("team kills counted towards a multikill: %+v", f.highlights)
	}
}

func TestTeamKillFieldFromPipe(t *testing.T) {
	old := feed
	feed = newTestFeed()
	defer func() { feed = old }()
	st.handlePipeLine([]byte(`{"ev":"action","kind":"kill","svtime":5,"attacker":"A","victim":"B","attacker_slot":1,"victim_slot":2,"team_kill":true}`))
	evs, _, _, _, _ := feed.snapshot(0)
	if len(evs) != 1 || !evs[0].TeamKill {
		t.Fatalf("team_kill lost: %+v", evs)
	}
}

func TestFollowCandidatesSpeclock(t *testing.T) {
	pl := []pipePlayer{
		{Slot: 0, Name: "WolfTV", Team: 3},
		{Slot: 1, Name: "Ax", Team: 1},
		{Slot: 2, Name: "Al", Team: 2},
		{Slot: 3, Name: "Spec", Team: 3},
		{Slot: 4, Name: "^7Wolf^1TV", Team: 1}, // ourselves on a team (never)
	}
	slots := func(c []pipePlayer) (s []int) {
		for _, p := range c {
			s = append(s, p.Slot)
		}
		return
	}
	if got := slots(followCandidates(pl, "WolfTV", 0)); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Errorf("no lock: %v", got)
	}
	if got := slots(followCandidates(pl, "WolfTV", 1)); len(got) != 1 || got[0] != 2 {
		t.Errorf("axis locked: %v", got)
	}
	if got := slots(followCandidates(pl, "WolfTV", 2)); len(got) != 1 || got[0] != 1 {
		t.Errorf("allies locked: %v", got)
	}
	if got := followCandidates(pl, "WolfTV", 3); len(got) != 0 {
		t.Errorf("both locked: %v", slots(got))
	}
}

func TestHumanSlotsBots(t *testing.T) {
	cands := []pipePlayer{{Slot: 1, Name: "Bot1", Bot: true}, {Slot: 2, Name: "Human"}, {Slot: 3, Name: "NoPing"}}
	// the client reports bots: everyone else is human, pings do not matter
	h := humanSlots(cands, map[string]int{"bot1": 50})
	if h[1] || !h[2] || !h[3] {
		t.Errorf("with bot flags: %v", h)
	}
	// old client (no bot flags): ping heuristic as before
	old := []pipePlayer{{Slot: 1, Name: "Bot1"}, {Slot: 2, Name: "Human"}}
	h = humanSlots(old, map[string]int{"bot1": 0, "human": 40})
	if h[1] || !h[2] {
		t.Errorf("ping heuristic: %v", h)
	}
	// bots are preferred less, never excluded: a bot-only pick still works
	got, ok := pickByHeat([]pipePlayer{{Slot: 1, Bot: true}}, map[int]float64{}, humanSlots([]pipePlayer{{Slot: 1, Bot: true}}, nil), -1)
	if !ok || got.Slot != 1 {
		t.Errorf("bot-only server: %v %v", got, ok)
	}
}

func TestPlayersReplySlotsReliable(t *testing.T) {
	for _, c := range []struct {
		line string
		want bool
	}{
		{`{"ev":"reply","id":%d,"slots_reliable":false,"players":[{"slot":1,"name":"A","team":1,"bot":true}]}`, false},
		{`{"ev":"reply","id":%d,"slots_reliable":true,"players":[{"slot":1,"name":"A","team":1}]}`, true},
		{`{"ev":"reply","id":%d,"players":[{"slot":1,"name":"A","team":1}]}`, true}, // old client
	} {
		ch := make(chan playersReply, 1)
		st.mu.Lock()
		if st.pending == nil {
			st.pending = map[int]chan playersReply{}
		}
		st.pending[4242] = ch
		st.mu.Unlock()
		st.handlePipeLine([]byte(strings.Replace(c.line, "%d", "4242", 1)))
		r := <-ch
		if r.reliable != c.want || len(r.players) != 1 {
			t.Errorf("%s: reliable %v, want %v", c.line, r.reliable, c.want)
		}
		st.mu.Lock()
		if st.slotsUnreliable == c.want {
			t.Errorf("%s: st.slotsUnreliable %v", c.line, st.slotsUnreliable)
		}
		st.mu.Unlock()
		if c.want == false && !r.players[0].Bot {
			t.Errorf("bot flag lost")
		}
	}
	st.mu.Lock()
	st.slotsUnreliable = false
	st.mu.Unlock()
}

func TestStatusSpeclockLimbo(t *testing.T) {
	in := &instance{name: "t", curTargetSlot: -1}
	in.handlePipeLine([]byte(`{"ev":"status","state":"active","map":"oasis","following_slot":-1,"speclock":1}`))
	in.mu.Lock()
	if in.tele.Speclock != 1 || in.speclockSeen != 1 {
		t.Fatalf("speclock: tele %d seen %d", in.tele.Speclock, in.speclockSeen)
	}
	in.mu.Unlock()
	// following now: the field is gone from the status line, the map keeps the lock
	in.handlePipeLine([]byte(`{"ev":"status","state":"active","map":"oasis","following_slot":5,"limbo":true}`))
	in.mu.Lock()
	if in.tele.Speclock != 0 || in.speclockSeen != 1 || !in.tele.Limbo {
		t.Fatalf("after follow: tele %d seen %d limbo %v", in.tele.Speclock, in.speclockSeen, in.tele.Limbo)
	}
	in.mu.Unlock()
	in.handlePipeLine([]byte(`{"ev":"mapchange","map":"goldrush"}`))
	in.handlePipeLine([]byte(`{"ev":"status","state":"active","map":"goldrush","following_slot":5}`))
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.speclockSeen != 0 || in.tele.Limbo {
		t.Fatalf("map change must clear: seen %d limbo %v", in.speclockSeen, in.tele.Limbo)
	}
}

func TestIPLimitRefusal(t *testing.T) {
	yes := []string{
		"Too many connections from your IP.",
		"Server Disconnected - ^1Too many connections from your IP.",
		"Only 3 connections per IP are allowed on this server!",
		"Only 1 connection per IP is allowed on this server!",
	}
	no := []string{"", "Server disconnected", "Duplicate NGUID", "Server is full."}
	for _, r := range yes {
		if !ipLimitRefusal(r) {
			t.Errorf("not recognised: %q", r)
		}
	}
	for _, r := range no {
		if ipLimitRefusal(r) {
			t.Errorf("false positive: %q", r)
		}
	}
}

func TestBlockAngleIP(t *testing.T) {
	g := &angleGuardT{blocked: map[string]time.Time{}, ipBlocked: map[string]time.Time{}}
	now := time.Now()
	if msg := g.blockAngleIP("1.2.3.4:27960", 4, now); !strings.Contains(msg, "angle 4") {
		t.Fatalf("first block: %q", msg)
	}
	if msg := g.blockAngleIP("1.2.3.4:27960", 4, now.Add(time.Minute)); msg != "" {
		t.Fatalf("second block must not alert again: %q", msg)
	}
	old := angleGuard.ipBlocked
	angleGuard.Lock()
	angleGuard.ipBlocked = g.ipBlocked
	angleGuard.Unlock()
	defer func() {
		angleGuard.Lock()
		angleGuard.ipBlocked = old
		angleGuard.Unlock()
	}()
	if !angleIPBlocked("1.2.3.4:27960", 4, now.Add(time.Hour)) {
		t.Error("angle 4 should be blocked")
	}
	if angleIPBlocked("1.2.3.4:27960", 3, now) || angleIPBlocked("5.6.7.8:27960", 4, now) {
		t.Error("only that angle on that server is blocked")
	}
	if angleIPBlocked("1.2.3.4:27960", 4, now.Add(angleBlockFor+time.Second)) {
		t.Error("block must expire")
	}
}

func TestWithETCameraCvars(t *testing.T) {
	old := cfg.Game
	defer func() { cfg.Game = old }()
	cfg.Game = "et"
	got := withETCameraCvars([]string{"+set", "rate", "25000"})
	if argValue(got, "rate") != "25000" || argValue(got, "snaps") != "40" || argValue(got, "b_backupcvars") != "0" {
		t.Errorf("et: %v", got)
	}
	cfg.Game = "rtcw"
	if got := withETCameraCvars([]string{"+set", "name", "x"}); len(got) != 3 {
		t.Errorf("rtcw must be left alone: %v", got)
	}
}

// A drop sends "Server Disconnected - <reason>" and right after it a second
// disconnect with "" (CL_Disconnect): the first reason must survive.
func TestDisconnectReasonKept(t *testing.T) {
	in := &instance{name: "t", curTargetSlot: -1}
	in.handlePipeLine([]byte(`{"ev":"status","state":"active","map":"oasis"}`))
	in.handlePipeLine([]byte(`{"ev":"disconnect","reason":"Server Disconnected - Too many connections from your IP."}`))
	in.handlePipeLine([]byte(`{"ev":"disconnect","reason":""}`))
	in.mu.Lock()
	reason := in.tele.Reason
	in.mu.Unlock()
	if !ipLimitRefusal(reason) {
		t.Fatalf("reason wiped by the empty second disconnect: %q", reason)
	}
	// after reconnecting, the next drop replaces the old reason
	in.handlePipeLine([]byte(`{"ev":"status","state":"active","map":"oasis"}`))
	in.handlePipeLine([]byte(`{"ev":"disconnect","reason":"Server Disconnected - kicked"}`))
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.tele.Reason != "Server Disconnected - kicked" {
		t.Fatalf("new drop reason: %q", in.tele.Reason)
	}
}

// The heat-spike cut is skipped only for a leader of a locked (or unknown) team.
func TestSpeclockedSlot(t *testing.T) {
	st.mu.Lock()
	oldSeen, oldSrv := st.speclockSeen, st.currentServer
	st.speclockSeen, st.currentServer = 1, "1.2.3.4:27960"
	st.mu.Unlock()
	plCache.Lock()
	oldPl := plCache.players
	oldPlSrv, oldAt, oldUnrel := plCache.server, plCache.at, plCache.unreliable
	plCache.players = []pipePlayer{{Slot: 1, Team: 1}, {Slot: 2, Team: 2}, {Slot: 3, Team: 3}}
	plCache.server, plCache.at, plCache.unreliable = "1.2.3.4:27960", time.Now(), false
	plCache.Unlock()
	defer func() {
		st.mu.Lock()
		st.speclockSeen, st.currentServer = oldSeen, oldSrv
		st.mu.Unlock()
		plCache.Lock()
		plCache.players, plCache.server, plCache.at, plCache.unreliable = oldPl, oldPlSrv, oldAt, oldUnrel
		plCache.Unlock()
	}()
	st.mu.Lock()
	got := []bool{speclockedSlotLocked(1), speclockedSlotLocked(2), speclockedSlotLocked(3), speclockedSlotLocked(9)}
	st.speclockSeen = 0
	none := speclockedSlotLocked(1)
	st.speclockSeen = 1
	st.currentServer = "5.6.7.8:27960" // cache of another server: unknown
	other := speclockedSlotLocked(2)
	st.mu.Unlock()
	if !got[0] || got[1] || !got[2] || !got[3] {
		t.Fatalf("axis locked: slots 1..3,9 -> %v", got)
	}
	if none {
		t.Fatal("no lock: nothing is locked")
	}
	if !other {
		t.Fatal("stale cache must count as locked")
	}
}

func TestResetDirectorClearsNameFollowAndSpeclock(t *testing.T) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.followByName, st.speclockSeen = true, 2
	resetDirectorLocked()
	if st.followByName || st.speclockSeen != 0 {
		t.Fatalf("reset: byName %v seen %d", st.followByName, st.speclockSeen)
	}
}
