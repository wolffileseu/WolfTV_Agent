package main

/* ------------------------------ chat bridge ---------------------------------
 *
 * Mirrors the game chat of the live ET to the panel and Twitch, and says
 * panel / Twitch messages back into the game:
 *
 *   ET  -> chat ring          the live client forwards every chat/tchat line
 *                             ({"ev":"chat"}, WolfTV client 1.4.0+)
 *   ET  -> Twitch             optional (et_to_twitch), needs a token with chat:edit
 *   web -> ET                 POST /chat/say from the panel
 *   Twitch "!say text" -> ET  who may use it is set in chat.json (twitch_say)
 *
 * Everything said into the game goes through ONE queue drained at most every
 * say_interval_ms, so neither the panel nor Twitch can flood a game server
 * (and get the camera kicked). Text is sanitised before it reaches ET's
 * command buffer: a ';' or '"' would otherwise run arbitrary console commands.
 *
 * Runtime settings live in chat.json next to config.json (like director.json)
 * and are changed live by the panel (POST /chat/config). Chat is off until
 * enabled there.
 */

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

/* -------------------------------- config ---------------------------------- */

// ChatConfig is chat.json.
type ChatConfig struct {
	Enabled           bool     `json:"enabled"`             // master switch: anything said into ET
	WebToET           bool     `json:"web_to_et"`           // accept POST /chat/say
	TwitchChannel     string   `json:"twitch_channel"`      // channel login; "" = no Twitch chat
	TwitchSay         string   `json:"twitch_say"`          // off|everyone|subs|vips|mods
	TwitchCommand     string   `json:"twitch_command"`      // default "!say"
	TwitchCooldownSec int      `json:"twitch_cooldown_sec"` // per Twitch user
	ETToTwitch        bool     `json:"et_to_twitch"`        // post game chat into Twitch chat
	ETServerToTwitch  bool     `json:"et_server_to_twitch"` // ... including server messages (records, banners)
	SayIntervalMs     int      `json:"say_interval_ms"`     // min gap between two says into ET
	MaxLen            int      `json:"max_len"`             // max message length (chars)
	BlockedWords      []string `json:"blocked_words"`       // case-insensitive substrings; message dropped
	ServerDefault     string   `json:"server_default"`      // allow|block: servers in neither list
	AllowedServers    []string `json:"allowed_servers"`     // ip:port where chat into the game is on
	BlockedServers    []string `json:"blocked_servers"`     // ip:port where it is off (wins)
}

func defaultChatConfig() ChatConfig {
	return ChatConfig{
		WebToET:           true,
		ETServerToTwitch:  true,
		TwitchSay:         "mods",
		TwitchCommand:     "!say",
		TwitchCooldownSec: 30,
		SayIntervalMs:     2500,
		MaxLen:            100,
	}
}

var twitchSayLevels = map[string]int{"off": 0, "mods": 1, "vips": 2, "subs": 3, "everyone": 4}

func clampChatConfig(c ChatConfig) ChatConfig {
	c.TwitchChannel = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(c.TwitchChannel), "#"))
	if !validTwitchLogin(c.TwitchChannel) {
		c.TwitchChannel = ""
	}
	if _, ok := twitchSayLevels[c.TwitchSay]; !ok {
		c.TwitchSay = "mods"
	}
	c.TwitchCommand = strings.TrimSpace(c.TwitchCommand)
	if c.TwitchCommand == "" || strings.ContainsAny(c.TwitchCommand, " \t") || strings.HasPrefix(c.TwitchCommand, "/") {
		c.TwitchCommand = "!say"
	}
	c.TwitchCooldownSec = clampInt(c.TwitchCooldownSec, 0, 3600)
	c.SayIntervalMs = clampInt(c.SayIntervalMs, 1000, 60000)
	if c.MaxLen == 0 {
		c.MaxLen = 100
	}
	c.MaxLen = clampInt(c.MaxLen, 10, 120)
	var bw []string
	for _, w := range c.BlockedWords {
		if w = strings.ToLower(strings.TrimSpace(w)); w != "" && len(bw) < 500 {
			bw = append(bw, w)
		}
	}
	c.BlockedWords = bw
	if c.ServerDefault != "block" {
		c.ServerDefault = "allow"
	}
	c.AllowedServers = normServerList(c.AllowedServers)
	c.BlockedServers = normServerList(c.BlockedServers)
	return c
}

// normServer lower-cases an address and adds the default ET port.
func normServer(a string) string {
	a = strings.ToLower(strings.TrimSpace(a))
	if a != "" && !strings.Contains(a, ":") {
		a += ":27960"
	}
	return a
}

func normServerList(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range in {
		if a = normServer(a); a != "" && !seen[a] && len(out) < 2000 {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// chatAllowedOn reports whether messages may be said into the game on server.
func (c ChatConfig) chatAllowedOn(server string) bool {
	s := normServer(server)
	for _, b := range c.BlockedServers {
		if b == s {
			return false
		}
	}
	for _, a := range c.AllowedServers {
		if a == s {
			return true
		}
	}
	return c.ServerDefault != "block"
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func validTwitchLogin(s string) bool {
	if len(s) < 3 || len(s) > 25 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

type chatConfigStore struct {
	mu  sync.Mutex
	cur ChatConfig
}

var ccfg = &chatConfigStore{cur: clampChatConfig(defaultChatConfig())}

func chatConfigFile() string { return filepath.Join(filepath.Dir(configPath), "chat.json") }

func loadChatConfig() {
	c := defaultChatConfig()
	if data, err := os.ReadFile(chatConfigFile()); err == nil {
		if err := json.Unmarshal(data, &c); err != nil {
			log.Printf("chat: %s is invalid (%v) -- chat stays off", chatConfigFile(), err)
			c = defaultChatConfig()
		}
	}
	ccfg.mu.Lock()
	ccfg.cur = clampChatConfig(c)
	ccfg.mu.Unlock()
}

func (s *chatConfigStore) get() ChatConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cur
	c.BlockedWords = append([]string(nil), s.cur.BlockedWords...)
	c.AllowedServers = append([]string(nil), s.cur.AllowedServers...)
	c.BlockedServers = append([]string(nil), s.cur.BlockedServers...)
	return c
}

// update merges a partial JSON object into the current config, clamps,
// stores and persists it.
func (s *chatConfigStore) update(patch []byte) (ChatConfig, error) {
	s.mu.Lock()
	c := s.cur
	if err := json.Unmarshal(patch, &c); err != nil {
		s.mu.Unlock()
		return ChatConfig{}, err
	}
	c = clampChatConfig(c)
	s.cur = c
	s.mu.Unlock()
	data, _ := json.MarshalIndent(c, "", "  ")
	tmp := chatConfigFile() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0644); err == nil {
		_ = os.Rename(tmp, chatConfigFile())
	} else {
		log.Printf("chat: could not persist chat.json: %v", err)
	}
	chatTwitchKick() // channel or ET->Twitch may have changed
	return c, nil
}

/* --------------------------------- ring ----------------------------------- */

// ChatMsg is one line of the merged chat (game, panel, Twitch).
type ChatMsg struct {
	Seq    int64  `json:"seq"`
	Time   int64  `json:"time"`   // unix ms
	Source string `json:"source"` // et | web | twitch
	Name   string `json:"name"`   // et: raw with colour codes
	Text   string `json:"text"`   // et: colour codes kept
	Team   bool   `json:"team,omitempty"`
	Server string `json:"server,omitempty"`
	Badge  string `json:"badge,omitempty"` // twitch: broadcaster|mod|vip|sub
	ToET   bool   `json:"to_et,omitempty"` // web/twitch line that was said into the game
	TV     bool   `json:"tv,omitempty"`    // et: a viewer on an ET:Legacy TV server
}

const chatRingLen = 300

type chatRing struct {
	mu   sync.Mutex
	seq  int64
	msgs []ChatMsg
}

var chat = &chatRing{}

func (r *chatRing) add(m ChatMsg) ChatMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	m.Seq = r.seq
	if m.Time == 0 {
		m.Time = time.Now().UnixMilli()
	}
	r.msgs = append(r.msgs, m)
	if len(r.msgs) > chatRingLen {
		r.msgs = append([]ChatMsg(nil), r.msgs[len(r.msgs)-chatRingLen:]...)
	}
	return m
}

func (r *chatRing) since(seq int64, limit int) ([]ChatMsg, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []ChatMsg{}
	for _, m := range r.msgs {
		if m.Seq > seq {
			out = append(out, m)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, r.seq
}

/* ---------------------------- text handling ------------------------------- */

// splitChatLine splits the server's chat line ("^7name^7: ^2text", team chat
// "^7(name^7): ...") into name and message. name is the sender's name from
// the client's configstrings (may be empty: console). Names may contain ": ",
// so the split is the first ": " whose prefix ends with the clean name.
func splitChatLine(raw, name string) (string, string) {
	cn := strings.ToLower(cleanName(name))
	if cn == "" {
		return splitUnnamedChat(raw)
	}
	from := 0
	for {
		i := strings.Index(raw[from:], ": ")
		if i < 0 {
			break
		}
		i += from
		pre := strings.ToLower(cleanName(raw[:i]))
		pre = strings.TrimSuffix(pre, ")")
		if cn == "" || strings.HasSuffix(pre, cn) {
			n := strings.TrimSpace(raw[:i])
			if name != "" {
				n = name
			} else if strings.HasPrefix(cleanName(n), "(") {
				n = strings.Trim(cleanName(n), "()")
			}
			return n, strings.TrimSpace(raw[i+2:])
		}
		from = i + 2
	}
	if name != "" {
		return name, cleanName(raw)
	}
	return "", strings.TrimSpace(raw)
}

// sanitizeSay makes user text safe for ET's command buffer and the server's
// say: no control characters, no quote or command separator, no backslash
// (infostring / escape trouble), single spaces, at most max runes.
func sanitizeSay(s string, max int) string {
	var b strings.Builder
	space := false
	n := 0
	for _, r := range s {
		switch {
		case r == utf8.RuneError, r < 0x20, r == 0x7f, unicode.Is(unicode.Cc, r), unicode.Is(unicode.Cf, r):
			continue
		case r == '"':
			r = '\''
		case r == ';':
			r = ','
		case r == '\\':
			r = '/'
		case r == '%':
			r = ' '
		}
		if unicode.IsSpace(r) {
			if space || b.Len() == 0 {
				continue
			}
			space = true
			r = ' '
		} else {
			space = false
		}
		if n >= max {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// sanitizeChatName is sanitizeSay for display names, without colour codes.
func sanitizeChatName(s string) string {
	return sanitizeSay(cleanName(s), 24)
}

func containsBlocked(text string, words []string) bool {
	if len(words) == 0 {
		return false
	}
	t := strings.ToLower(cleanName(text))
	for _, w := range words {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}

/* ---------------------------- saying into ET ------------------------------ */

type sayReq struct {
	source, name, text string
}

var (
	sayQueue = make(chan sayReq, 8)
	sayOnce  sync.Once
)

type chatErr struct {
	code int
	msg  string
}

func (e *chatErr) Error() string { return e.msg }

// chatSay validates and queues one message for the game. source is web or
// twitch. It never blocks.
func chatSay(source, name, text string) error {
	c := ccfg.get()
	if !c.Enabled {
		return &chatErr{403, "chat bridge is off"}
	}
	if source == "web" && !c.WebToET {
		return &chatErr{403, "web chat into the game is off"}
	}
	name = sanitizeChatName(name)
	text = sanitizeSay(text, c.MaxLen)
	if name == "" || text == "" {
		return &chatErr{400, "name and text required"}
	}
	if containsBlocked(text, c.BlockedWords) || containsBlocked(name, c.BlockedWords) {
		return &chatErr{422, "message blocked by the word filter"}
	}
	st.mu.Lock()
	up := st.pipeUp && st.tele.State == "active"
	srv := st.currentServer
	st.mu.Unlock()
	if !up {
		return &chatErr{503, "the camera is not on a server right now"}
	}
	if !c.chatAllowedOn(srv) {
		return &chatErr{423, "chat into the game is switched off on this server"}
	}
	sayOnce.Do(func() { goGuarded("chat-say", sayLoop) })
	select {
	case sayQueue <- sayReq{source, name, text}:
	default:
		return &chatErr{429, "too many messages right now — try again in a few seconds"}
	}
	chat.add(ChatMsg{Source: source, Name: name, Text: text, Server: srv, ToET: true})
	return nil
}

// sayLine renders the console line for one message: say "^9[Web] ^7name^7: text".
func sayLine(r sayReq) string {
	tag := "^9[Web]"
	if r.source == "twitch" {
		tag = "^6[Twitch]"
	}
	return fmt.Sprintf(`say "%s ^7%s^7: %s"`, tag, r.name, r.text)
}

// sayLoop drains the queue at the configured pace.
func sayLoop() {
	for r := range sayQueue {
		line := sayLine(r)
		st.mu.Lock()
		ok := st.pipeExecLocked(line)
		st.mu.Unlock()
		if !ok {
			log.Printf("chat: dropped %s message (pipeline down)", r.source)
		} else {
			log.Printf("chat: %s -> game: %s", r.source, line) // what went in, to compare with the echo below
		}
		time.Sleep(time.Duration(ccfg.get().SayIntervalMs) * time.Millisecond)
	}
}

/* --------------------------- game chat events ----------------------------- */

// gameChat is one {"ev":"chat"} line from the client.
type gameChat struct {
	raw, name           string
	team, self, private bool
	tv                  bool // viewer line from an ET:Legacy TV server
}

// onGameChat handles {"ev":"chat"} from the live instance. Caller holds st.mu.
func onGameChatLocked(c gameChat, server string) {
	if c.private {
		// a whisper (to the camera, or one it merely sees): never public --
		// not into the web chat ring, never to Twitch. The text is not logged.
		log.Printf("chat: private message dropped (not shown, not forwarded)")
		return
	}
	if c.self { // our own say echoed back: already in the ring as web/twitch
		// logged: what the server made of it (a second echo or changed text
		// shows a server-side relay or filter)
		log.Printf("chat: game echoed our say (team %v): %q", c.team, c.raw)
		return
	}
	raw := c.raw
	if c.tv {
		raw = stripTVPrefix(raw)
	}
	n, text := splitChatLine(raw, c.name)
	if text == "" {
		return
	}
	chat.add(ChatMsg{Source: "et", Name: n, Text: text, Team: c.team, Server: server, TV: c.tv})
	if cc := ccfg.get(); !c.team && cc.ETToTwitch {
		if line, ok := twitchLineForGameChat(n, text, cc.ETServerToTwitch); ok {
			chatTwitchPost(line)
		}
	}
}

// stripTVPrefix drops the "^1TV^7: " an ET:Legacy TV server puts in front of
// a viewer's line (etlegacy src/tvgame/tvg_cmds.c TVG_SayTo, "%c%cTV%c%c: "),
// so the rest splits like a game line ("^7name^7: ^2text"). Pure (tested).
func stripTVPrefix(raw string) string {
	i := strings.Index(raw, ": ")
	if i < 0 || !strings.EqualFold(strings.TrimSpace(cleanName(raw[:i])), "TV") {
		return raw
	}
	return raw[i+2:]
}

// splitUnnamedChat: a chat line without a sender slot. Players' lines carry
// the game's "^7: " (name, colour reset, colon); anything else -- spree
// records, banners, "console: ..." -- is a server message. Pure (tested).
func splitUnnamedChat(raw string) (string, string) {
	for _, sep := range []string{"^7): ", "^7: "} {
		if i := strings.Index(raw, sep); i > 0 {
			n := strings.TrimPrefix(raw[:i], "^7")
			if sep == "^7): " {
				n = strings.TrimPrefix(n, "(")
			}
			if strings.TrimSpace(cleanName(n)) != "" {
				return n, strings.TrimSpace(raw[i+len(sep):])
			}
		}
	}
	if c := strings.ToLower(cleanName(raw)); strings.HasPrefix(c, "console: ") {
		return "console", strings.TrimSpace(raw[strings.Index(raw, ": ")+2:])
	}
	return "", strings.TrimSpace(raw)
}

// isServerChat: no player behind the line.
func isServerChat(name string) bool {
	n := strings.ToLower(strings.TrimSpace(cleanName(name)))
	return n == "" || n == "console"
}

// twitchLineForGameChat: how a game line reads in the Twitch chat. Pure (tested).
// ircSafe drops control characters (CR, LF, NUL, ...) from a chat line.
func ircSafe(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s))
}

func twitchLineForGameChat(name, text string, withServer bool) (string, bool) {
	t := strings.TrimSpace(cleanName(text))
	if t == "" {
		return "", false
	}
	if isServerChat(name) {
		if !withServer {
			return "", false
		}
		return "📢 [Server] " + t, true
	}
	return fmt.Sprintf("🎮 %s: %s", strings.TrimSpace(cleanName(name)), t), true
}

/* ------------------------------- Twitch IRC ------------------------------- */

const (
	twitchIRCAddr   = "irc.chat.twitch.tv:6697"
	twitchPostEvery = 1600 * time.Millisecond // 20 msgs / 30 s for a normal account
	twitchReadIdle  = 6 * time.Minute         // Twitch PINGs about every 5 min
)

type twitchChatState struct {
	mu        sync.Mutex
	connected bool
	channel   string
	nick      string
	canWrite  bool
	lastErr   string
	conn      net.Conn
	cooldown  map[string]time.Time
	out       chan string
	kick      chan struct{}
}

var tchat = &twitchChatState{out: make(chan string, 20), kick: make(chan struct{}, 1), cooldown: map[string]time.Time{}}

func chatTwitchKick() {
	tchat.mu.Lock()
	c := tchat.conn
	tchat.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	select {
	case tchat.kick <- struct{}{}:
	default:
	}
}

func chatTwitchPost(line string) {
	// the name comes from a game server's configstring: a CR/LF in it would
	// end the PRIVMSG and let a server send raw IRC commands as our account
	line = ircSafe(line)
	if line == "" {
		return
	}
	select {
	case tchat.out <- line:
	default: // Twitch slower than the game chat: drop rather than pile up
	}
}

func (t *twitchChatState) status() map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	return map[string]any{"connected": t.connected, "channel": t.channel, "nick": t.nick,
		"can_write": t.canWrite, "note": t.lastErr}
}

func (t *twitchChatState) setErr(e string) {
	t.mu.Lock()
	t.lastErr = e
	t.mu.Unlock()
	if e != "" {
		log.Println("twitch chat:", e)
	}
}

// twitchChatAuth returns an access token and its login if the agent's Twitch
// token carries chat:read + chat:edit; otherwise "" (read anonymously).
func twitchChatAuth() (token, login string, why string) {
	if twitch == nil {
		return "", "", "Twitch is not connected: chat is read-only (connect it in the panel under System)"
	}
	twitch.mu.Lock()
	err := twitch.ensureTokenLocked()
	tok := twitch.accessToken
	twitch.mu.Unlock()
	if err != nil {
		return "", "", "Twitch token unavailable (" + err.Error() + "): read-only"
	}
	login, scopes, err := validateTwitchToken(tok)
	if err != nil {
		return "", "", err.Error()
	}
	has := map[string]bool{}
	for _, s := range scopes {
		has[s] = true
	}
	if !has["chat:read"] || !has["chat:edit"] {
		return "", "", "the Twitch token lacks chat:read/chat:edit -- reconnect Twitch (panel: System -> Connect with Twitch, or 'twitch login'); read-only for now"
	}
	return tok, login, ""
}

// twitchChatLoop keeps one IRC connection to the configured channel. Started
// once from main; idles while no channel is configured.
func twitchChatLoop() {
	backoff := 5 * time.Second
	for {
		c := ccfg.get()
		if c.TwitchChannel == "" {
			tchat.mu.Lock()
			tchat.connected, tchat.channel = false, ""
			tchat.mu.Unlock()
			select {
			case <-tchat.kick:
			case <-time.After(30 * time.Second):
			}
			continue
		}
		start := time.Now()
		err := twitchChatSession(c.TwitchChannel)
		tchat.mu.Lock()
		tchat.connected, tchat.conn = false, nil
		tchat.mu.Unlock()
		if err != nil {
			tchat.setErr(err.Error())
		}
		if time.Since(start) > 2*time.Minute {
			backoff = 5 * time.Second
		}
		select {
		case <-tchat.kick:
			backoff = 5 * time.Second
		case <-time.After(backoff):
			if backoff < 2*time.Minute {
				backoff *= 2
			}
		}
	}
}

func twitchChatSession(channel string) error {
	token, login, why := twitchChatAuth()
	nick := login
	if token == "" {
		nick = "justinfan" + strconv.Itoa(10000+int(time.Now().UnixNano()%80000))
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", twitchIRCAddr, &tls.Config{ServerName: "irc.chat.twitch.tv"})
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()
	var wmu sync.Mutex
	write := func(s string) error {
		wmu.Lock()
		defer wmu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err := conn.Write([]byte(s + "\r\n"))
		return err
	}
	_ = write("CAP REQ :twitch.tv/tags twitch.tv/commands")
	if token != "" {
		_ = write("PASS oauth:" + token)
	}
	_ = write("NICK " + nick)
	if err := write("JOIN #" + channel); err != nil {
		return err
	}
	tchat.mu.Lock()
	tchat.conn, tchat.connected, tchat.channel, tchat.nick = conn, true, channel, nick
	tchat.canWrite, tchat.lastErr = token != "", why
	tchat.mu.Unlock()
	if why != "" {
		log.Println("twitch chat:", why)
	}
	log.Printf("twitch chat: joined #%s as %s", channel, nick)

	done := make(chan struct{})
	defer close(done)
	if token != "" {
		goGuarded("twitch-chat-post", func() {
			for {
				select {
				case <-done:
					return
				case line := <-tchat.out:
					if write("PRIVMSG #"+channel+" :"+line) != nil {
						return
					}
					time.Sleep(twitchPostEvery)
				}
			}
		})
	}

	rd := bufio.NewReaderSize(conn, 16*1024)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(twitchReadIdle))
		line, err := rd.ReadString('\n')
		if err != nil {
			return fmt.Errorf("connection lost: %w", err)
		}
		m := parseIRC(strings.TrimRight(line, "\r\n"))
		switch m.cmd {
		case "PING":
			_ = write("PONG :" + m.trailing)
		case "RECONNECT":
			return fmt.Errorf("server asked to reconnect")
		case "NOTICE":
			if strings.Contains(strings.ToLower(m.trailing), "authentication failed") {
				return fmt.Errorf("login failed: %s", m.trailing)
			}
		case "PRIVMSG":
			onTwitchMessage(m)
		}
	}
}

type ircMsg struct {
	tags     map[string]string
	nick     string
	cmd      string
	trailing string
}

// parseIRC parses "@tags :nick!u@h CMD params :trailing".
func parseIRC(line string) ircMsg {
	m := ircMsg{tags: map[string]string{}}
	if strings.HasPrefix(line, "@") {
		sp := strings.IndexByte(line, ' ')
		if sp < 0 {
			return m
		}
		for _, kv := range strings.Split(line[1:sp], ";") {
			k, v, _ := strings.Cut(kv, "=")
			v = strings.NewReplacer(`\s`, " ", `\:`, ";", `\\`, `\`, `\r`, "", `\n`, "").Replace(v)
			m.tags[k] = v
		}
		line = line[sp+1:]
	}
	if strings.HasPrefix(line, ":") {
		sp := strings.IndexByte(line, ' ')
		if sp < 0 {
			return m
		}
		pre := line[1:sp]
		if i := strings.IndexByte(pre, '!'); i >= 0 {
			pre = pre[:i]
		}
		m.nick = pre
		line = line[sp+1:]
	}
	if i := strings.Index(line, " :"); i >= 0 {
		m.trailing = line[i+2:]
		line = line[:i]
	}
	if f := strings.Fields(line); len(f) > 0 {
		m.cmd = f[0]
	}
	if m.cmd == "PING" && m.trailing == "" {
		m.trailing = "tmi.twitch.tv"
	}
	return m
}

// twitchRank: 4 broadcaster, 3 mod, 2 vip, 1 sub, 0 everyone else.
func twitchRank(tags map[string]string) (int, string) {
	b := tags["badges"]
	switch {
	case strings.Contains(b, "broadcaster/"):
		return 4, "broadcaster"
	case tags["mod"] == "1" || strings.Contains(b, "moderator/"):
		return 3, "mod"
	case tags["vip"] == "1" || strings.Contains(b, "vip/"):
		return 2, "vip"
	case tags["subscriber"] == "1" || strings.Contains(b, "subscriber/") || strings.Contains(b, "founder/"):
		return 1, "sub"
	}
	return 0, ""
}

// twitchMayUse reports whether a user of rank may use !say under level.
func twitchMayUse(level string, rank int) bool {
	switch level {
	case "everyone":
		return true
	case "subs":
		return rank >= 1
	case "vips":
		return rank >= 2
	case "mods":
		return rank >= 3
	}
	return false
}

func onTwitchMessage(m ircMsg) {
	name := m.tags["display-name"]
	if name == "" {
		name = m.nick
	}
	rank, badge := twitchRank(m.tags)
	text := strings.TrimSpace(m.trailing)
	if strings.HasPrefix(text, "\x01ACTION ") { // /me
		text = strings.TrimSuffix(strings.TrimPrefix(text, "\x01ACTION "), "\x01")
	}
	if onTwitchVote(m.nick, name, text) { // !vote: counted, not shown in the chat
		return
	}
	c := ccfg.get()
	cmd, rest, _ := strings.Cut(text, " ")
	if strings.EqualFold(cmd, c.TwitchCommand) && strings.TrimSpace(rest) != "" {
		if !twitchMayUse(c.TwitchSay, rank) {
			chat.add(ChatMsg{Source: "twitch", Name: name, Text: text, Badge: badge})
			return
		}
		key := strings.ToLower(m.nick)
		now := time.Now()
		tchat.mu.Lock()
		last := tchat.cooldown[key]
		ok := rank >= 3 || now.Sub(last) >= time.Duration(c.TwitchCooldownSec)*time.Second
		if ok {
			tchat.cooldown[key] = now
			if len(tchat.cooldown) > 5000 {
				tchat.cooldown = map[string]time.Time{}
			}
		}
		tchat.mu.Unlock()
		if ok {
			err := chatSay("twitch", name, strings.TrimSpace(rest))
			if err == nil {
				return // chatSay put it in the ring (to_et)
			}
			log.Printf("twitch chat: !say from %s not sent: %v", name, err)
			if ce, isCE := err.(*chatErr); isCE && (ce.code == 423 || ce.code == 503 || ce.code == 403) {
				chatTwitchPost("@" + name + " " + ce.msg + ".")
			}
		}
	}
	chat.add(ChatMsg{Source: "twitch", Name: name, Text: text, Badge: badge})
}

/* ---------------------------------- HTTP ---------------------------------- */

// handleChat: GET /chat?since=<seq>&limit=<n> -> {"seq", "messages", "enabled", "twitch"}.
func handleChat(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > chatRingLen {
		limit = 100
	}
	msgs, seq := chat.since(since, limit)
	c := ccfg.get()
	st.mu.Lock()
	srv := st.currentServer
	st.mu.Unlock()
	writeJSON(w, 200, map[string]any{"seq": seq, "messages": msgs, "enabled": c.Enabled,
		"web_to_et": c.Enabled && c.WebToET, "max_len": c.MaxLen, "twitch": tchat.status(),
		"server": srv, "server_chat": c.chatAllowedOn(srv)})
}

// handleChatSay: POST /chat/say {"source":"web","name":"..","text":".."}.
func handleChatSay(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "POST"})
		return
	}
	var req struct{ Source, Name, Text string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON"})
		return
	}
	if req.Source != "web" && req.Source != "twitch" {
		req.Source = "web"
	}
	if err := chatSay(req.Source, req.Name, req.Text); err != nil {
		code := 400
		if ce, ok := err.(*chatErr); ok {
			code = ce.code
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleChatConfig: GET current chat.json, POST a partial update (live).
func handleChatConfig(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, ccfg.get())
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "GET or POST"})
		return
	}
	body, err := readLimited(r, 64*1024)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	c, err := ccfg.update(body)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	log.Printf("chat: config updated via panel (enabled %v, twitch #%s, !say %s, ET->Twitch %v)",
		c.Enabled, c.TwitchChannel, c.TwitchSay, c.ETToTwitch)
	writeJSON(w, 200, c)
}

func readLimited(r *http.Request, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("body too large")
	}
	return b, nil
}

// setupChat loads chat.json and starts the Twitch chat loop. Called from main.
func setupChat() {
	loadChatConfig()
	goGuarded("twitch-chat", twitchChatLoop)
}
