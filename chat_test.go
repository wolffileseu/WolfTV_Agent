package main

import (
	"bufio"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSplitChatLine(t *testing.T) {
	cases := []struct{ raw, name, wantName, wantText string }{
		{"^7^1Rambo^7: ^2gg all", "^1Rambo", "^1Rambo", "^2gg all"},
		{"^7(^1Rambo^7): ^5push", "^1Rambo", "^1Rambo", "^5push"},
		{"^7a: b^7: hello: world", "a: b", "a: b", "hello: world"}, // ": " inside the name
		{"console: server restarts", "", "console", "server restarts"},
		{"no separator at all", "", "", "no separator at all"},
		{"Map Spree record: 39 by DrunkenOne (28 July 2026 15:19)", "", "", "Map Spree record: 39 by DrunkenOne (28 July 2026 15:19)"},
		{"^1Rambo^7: ^2gg: all", "", "^1Rambo", "^2gg: all"},
		{"^7(^1Rambo^7): ^5push", "", "^1Rambo", "^5push"},
	}
	for _, c := range cases {
		n, txt := splitChatLine(c.raw, c.name)
		if n != c.wantName || txt != c.wantText {
			t.Errorf("splitChatLine(%q,%q) = %q,%q want %q,%q", c.raw, c.name, n, txt, c.wantName, c.wantText)
		}
	}
}

// Nothing a viewer types may escape the say command: ; and " would run
// arbitrary console commands in the camera client.
func TestSanitizeSayBlocksCommandInjection(t *testing.T) {
	in := "hi\"; quit; rcon x\\y\n\r\t%s  \x00\x1b end"
	got := sanitizeSay(in, 100)
	for _, bad := range []string{`"`, ";", "\\", "\n", "\r", "\t", "%", "\x00", "\x1b", "  "} {
		if strings.Contains(got, bad) {
			t.Fatalf("sanitizeSay left %q in %q", bad, got)
		}
	}
	if got != "hi', quit, rcon x/y s end" {
		t.Fatalf("sanitizeSay = %q", got)
	}
	if n := len([]rune(sanitizeSay(strings.Repeat("ä", 300), 50))); n != 50 {
		t.Fatalf("length cap: %d runes", n)
	}
	if got := sanitizeChatName("^1Ram^7bo;"); got != "Rambo," {
		t.Fatalf("sanitizeChatName = %q", got)
	}
}

func TestParseIRCPrivmsg(t *testing.T) {
	m := parseIRC(`@badges=moderator/1,subscriber/12;display-name=Foo\sBar;mod=1 :foo!foo@foo.tmi.twitch.tv PRIVMSG #wolffiles :!say hello there`)
	if m.cmd != "PRIVMSG" || m.nick != "foo" || m.trailing != "!say hello there" || m.tags["display-name"] != "Foo Bar" {
		t.Fatalf("parse: %+v", m)
	}
	if r, b := twitchRank(m.tags); r != 3 || b != "mod" {
		t.Fatalf("rank %d %q", r, b)
	}
	if p := parseIRC("PING :tmi.twitch.tv"); p.cmd != "PING" || p.trailing != "tmi.twitch.tv" {
		t.Fatalf("ping: %+v", p)
	}
}

func TestTwitchSayPermissions(t *testing.T) {
	ranks := map[string]int{"viewer": 0, "sub": 1, "vip": 2, "mod": 3, "broadcaster": 4}
	want := map[string][]string{
		"off":      {},
		"mods":     {"mod", "broadcaster"},
		"vips":     {"vip", "mod", "broadcaster"},
		"subs":     {"sub", "vip", "mod", "broadcaster"},
		"everyone": {"viewer", "sub", "vip", "mod", "broadcaster"},
	}
	for level, allowed := range want {
		ok := map[string]bool{}
		for _, a := range allowed {
			ok[a] = true
		}
		for who, r := range ranks {
			if twitchMayUse(level, r) != ok[who] {
				t.Errorf("level %s, %s: got %v", level, who, !ok[who])
			}
		}
	}
}

func TestClampChatConfig(t *testing.T) {
	c := clampChatConfig(ChatConfig{TwitchChannel: "#WolfFiles_TV", TwitchSay: "bogus", TwitchCommand: "/say",
		SayIntervalMs: 10, MaxLen: 999, BlockedWords: []string{"  BadWord ", ""}})
	if c.TwitchChannel != "wolffiles_tv" || c.TwitchSay != "mods" || c.TwitchCommand != "!say" ||
		c.SayIntervalMs != 1000 || c.MaxLen != 120 || len(c.BlockedWords) != 1 || c.BlockedWords[0] != "badword" {
		t.Fatalf("clamp: %+v", c)
	}
	if clampChatConfig(ChatConfig{TwitchChannel: "bad channel!"}).TwitchChannel != "" {
		t.Fatal("invalid channel accepted")
	}
}

// withChat isolates the chat globals and gives the live instance a pipe whose
// other end the test reads.
func withChat(t *testing.T, c ChatConfig) *bufio.Reader {
	t.Helper()
	oldPath, oldCfg, oldRing := configPath, ccfg.get(), chat
	configPath = filepath.Join(t.TempDir(), "config.json")
	ccfg.mu.Lock()
	ccfg.cur = clampChatConfig(c)
	ccfg.mu.Unlock()
	chat = &chatRing{}
	a, b := net.Pipe()
	pc := newPipeConn(a, time.Second, nil)
	st.mu.Lock()
	oldPipe, oldUp, oldState, oldSrv := st.pipe, st.pipeUp, st.tele.State, st.currentServer
	st.pipe, st.pipeUp, st.tele.State, st.currentServer = pc, true, "active", "1.2.3.4:27960"
	st.mu.Unlock()
	t.Cleanup(func() {
		st.mu.Lock()
		st.pipe, st.pipeUp, st.tele.State, st.currentServer = oldPipe, oldUp, oldState, oldSrv
		st.mu.Unlock()
		_ = a.Close()
		_ = b.Close()
		configPath = oldPath
		ccfg.mu.Lock()
		ccfg.cur = oldCfg
		ccfg.mu.Unlock()
		chat = oldRing
	})
	return bufio.NewReader(b)
}

func TestChatSayReachesETSanitised(t *testing.T) {
	rd := withChat(t, ChatConfig{Enabled: true, WebToET: true, SayIntervalMs: 1000, MaxLen: 100})
	if err := chatSay("web", "Wahke", `hello"; quit`); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { l, _ := rd.ReadString('\n'); done <- l }()
	select {
	case l := <-done:
		var m pipeMsg
		if json.Unmarshal([]byte(l), &m) != nil || m.Cmd != "exec" {
			t.Fatalf("pipe got %q", l)
		}
		if m.Line != `say "^9[Web] ^7Wahke^7: hello', quit"` {
			t.Fatalf("say line %q", m.Line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nothing reached the pipe")
	}
	msgs, _ := chat.since(0, 10)
	if len(msgs) != 1 || msgs[0].Source != "web" || !msgs[0].ToET || msgs[0].Server != "1.2.3.4:27960" {
		t.Fatalf("ring: %+v", msgs)
	}
}

func TestChatSayRefusals(t *testing.T) {
	withChat(t, ChatConfig{Enabled: false, WebToET: true})
	if err := chatSay("web", "a", "b"); err == nil || err.(*chatErr).code != 403 {
		t.Fatalf("disabled: %v", err)
	}
	ccfg.mu.Lock()
	ccfg.cur = clampChatConfig(ChatConfig{Enabled: true, WebToET: true, BlockedWords: []string{"spam"}})
	ccfg.mu.Unlock()
	if err := chatSay("web", "a", "buy SPAM now"); err == nil || err.(*chatErr).code != 422 {
		t.Fatalf("word filter: %v", err)
	}
	st.mu.Lock()
	st.tele.State = "connecting"
	st.mu.Unlock()
	if err := chatSay("web", "a", "hi"); err == nil || err.(*chatErr).code != 503 {
		t.Fatalf("not on a server: %v", err)
	}
}

func TestGameChatIntoRingSkipsSelf(t *testing.T) {
	withChat(t, ChatConfig{})
	st.handlePipeLine([]byte(`{"ev":"chat","team":false,"client":3,"name":"^1Rambo","self":false,"text":"^7^1Rambo^7: ^2gg","svtime":1}`))
	st.handlePipeLine([]byte(`{"ev":"chat","team":false,"client":0,"name":"WolfTV","self":true,"text":"^7WolfTV^7: ^9[Web] x: y","svtime":2}`))
	msgs, _ := chat.since(0, 10)
	if len(msgs) != 1 || msgs[0].Name != "^1Rambo" || msgs[0].Text != "^2gg" || msgs[0].Source != "et" {
		t.Fatalf("ring: %+v", msgs)
	}
}

func TestChatConfigPersists(t *testing.T) {
	withChat(t, ChatConfig{})
	c, err := ccfg.update([]byte(`{"enabled":true,"twitch_say":"subs"}`))
	if err != nil || !c.Enabled || c.TwitchSay != "subs" {
		t.Fatalf("update: %+v %v", c, err)
	}
	ccfg.mu.Lock()
	ccfg.cur = ChatConfig{}
	ccfg.mu.Unlock()
	loadChatConfig()
	if g := ccfg.get(); !g.Enabled || g.TwitchSay != "subs" {
		t.Fatalf("reloaded: %+v", g)
	}
}

func TestChatPerServer(t *testing.T) {
	withChat(t, ChatConfig{Enabled: true, WebToET: true, BlockedServers: []string{"1.2.3.4:27960"}})
	if err := chatSay("web", "a", "hi"); err == nil || err.(*chatErr).code != 423 {
		t.Fatalf("blocked server: %v", err)
	}
	c := clampChatConfig(ChatConfig{ServerDefault: "block", AllowedServers: []string{"9.9.9.9", " 1.1.1.1:27961 "},
		BlockedServers: []string{"9.9.9.9:27960"}})
	cases := map[string]bool{"9.9.9.9:27960": false, "1.1.1.1:27961": true, "5.5.5.5:27960": false, "": false}
	for srv, want := range cases {
		if got := c.chatAllowedOn(srv); got != want {
			t.Errorf("block default, %q: got %v", srv, got)
		}
	}
	if !clampChatConfig(ChatConfig{}).chatAllowedOn("5.5.5.5:27960") {
		t.Error("default must allow")
	}
}

func TestTwitchLineForGameChat(t *testing.T) {
	cases := []struct {
		name, text string
		srv        bool
		want       string
		ok         bool
	}{
		{"", "Map Spree record: 39 by ^1Drunken^7One", true, "📢 [Server] Map Spree record: 39 by DrunkenOne", true},
		{"console", "restart in 5", true, "📢 [Server] restart in 5", true},
		{"", "banner", false, "", false},
		{"^1Rambo", "^2gg", false, "🎮 Rambo: gg", true},
		{"^1Rambo", "^7", true, "", false},
	}
	for _, c := range cases {
		got, ok := twitchLineForGameChat(c.name, c.text, c.srv)
		if got != c.want || ok != c.ok {
			t.Errorf("%q %q: got %q %v", c.name, c.text, got, ok)
		}
	}
}
