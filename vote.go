package main

/* ----------------------------- viewer votes --------------------------------
 *
 * The panel starts a vote (which server comes next), the viewers vote in the
 * Twitch chat with "!vote 2" or on the panel's public watch page, the panel
 * ends it when the rotation is due and switches to the winner.
 *
 *   POST /vote      {"title","options":[{"label","key"}],"seconds"}  start
 *   GET  /vote      the open (or last) vote with the counts
 *   POST /vote/cast {"voter","n"}                                    web ballot
 *   POST /vote/end  {}                                               close, winner
 *
 * One ballot per voter (Twitch login, or the web visitor's anonymous id); a
 * later ballot replaces the earlier one. The agent only counts: the options'
 * keys (server addresses) mean nothing to it. Twitch is told at the start,
 * one minute before the end and the result -- if the chat can write.
 */

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type VoteOption struct {
	N     int    `json:"n"`
	Label string `json:"label"`
	Key   string `json:"key"`
	Votes int    `json:"votes"`
}

type voteState struct {
	sync.Mutex
	id      int64
	title   string
	options []VoteOption
	started time.Time
	ends    time.Time
	ballots map[string]int // voter -> option number
	closed  bool
	winner  int
	lastAsk time.Time // last "!vote" (no number) answer in the chat
}

var vote = &voteState{}

const (
	voteMaxOptions = 6
	voteMaxBallots = 20000
)

// tallyVotes counts the ballots per option. Pure (tested).
func tallyVotes(opts []VoteOption, ballots map[string]int) []VoteOption {
	out := make([]VoteOption, len(opts))
	copy(out, opts)
	for i := range out {
		out[i].Votes = 0
	}
	for _, n := range ballots {
		if n >= 1 && n <= len(out) {
			out[n-1].Votes++
		}
	}
	return out
}

// voteWinner: most votes; a tie goes to the earlier option (the panel lists
// them in its own preference order). 0 = no options. Pure (tested).
func voteWinner(t []VoteOption) int {
	best := 0
	for i, o := range t {
		if best == 0 || o.Votes > t[best-1].Votes {
			best = i + 1
		}
	}
	return best
}

func cleanVoteLabel(s string) string {
	s = sanitizeSay(cleanName(s), 80)
	return strings.TrimSpace(s)
}

func (v *voteState) openLocked(now time.Time) bool {
	return v.id != 0 && !v.closed && now.Before(v.ends)
}

func (v *voteState) viewLocked(now time.Time) map[string]any {
	if v.id == 0 {
		return map[string]any{"open": false, "id": 0}
	}
	t := tallyVotes(v.options, v.ballots)
	m := map[string]any{"id": v.id, "open": v.openLocked(now), "title": v.title, "options": t,
		"total": len(v.ballots), "started": v.started.Unix(), "ends": v.ends.Unix(), "closed": v.closed}
	if left := int(v.ends.Sub(now).Seconds()); left > 0 && !v.closed {
		m["ends_in_sec"] = left
	}
	if v.closed && v.winner > 0 {
		m["winner"] = t[v.winner-1]
	}
	return m
}

func voteOptionsLine(opts []VoteOption) string {
	var parts []string
	for _, o := range opts {
		parts = append(parts, fmt.Sprintf("%d) %s", o.N, o.Label))
	}
	return strings.Join(parts, "  ")
}

func startVote(title string, opts []VoteOption, secs int) (map[string]any, error) {
	if len(opts) < 2 || len(opts) > voteMaxOptions {
		return nil, fmt.Errorf("options: 2 to %d", voteMaxOptions)
	}
	if secs < 30 || secs > 3600 {
		return nil, fmt.Errorf("seconds: 30..3600")
	}
	clean := make([]VoteOption, 0, len(opts))
	for i, o := range opts {
		l := cleanVoteLabel(o.Label)
		if l == "" {
			return nil, fmt.Errorf("option %d has no label", i+1)
		}
		if len(o.Key) > 200 {
			return nil, fmt.Errorf("option %d: key too long", i+1)
		}
		clean = append(clean, VoteOption{N: i + 1, Label: l, Key: o.Key})
	}
	title = cleanVoteLabel(title)
	if title == "" {
		title = "Next server"
	}
	now := time.Now()
	vote.Lock()
	vote.id = now.UnixNano() / 1e6
	vote.title, vote.options, vote.started, vote.ends = title, clean, now, now.Add(time.Duration(secs)*time.Second)
	vote.ballots, vote.closed, vote.winner = map[string]int{}, false, 0
	id := vote.id
	view := vote.viewLocked(now)
	vote.Unlock()
	log.Printf("vote: started %q, %d options, %ds", title, len(clean), secs)
	chatTwitchPost(fmt.Sprintf("🗳️ %s — vote with !vote 1-%d: %s (%s)", title, len(clean), voteOptionsLine(clean), fmtDuration(time.Duration(secs)*time.Second)))
	if secs >= 120 {
		goGuarded("vote-reminder", func() {
			time.Sleep(time.Duration(secs-60) * time.Second)
			vote.Lock()
			still := vote.id == id && vote.openLocked(time.Now())
			t := tallyVotes(vote.options, vote.ballots)
			vote.Unlock()
			if still {
				chatTwitchPost(fmt.Sprintf("🗳️ 1 minute left — !vote 1-%d: %s", len(t), voteTallyLine(t)))
			}
		})
	}
	return view, nil
}

func voteTallyLine(t []VoteOption) string {
	var parts []string
	for _, o := range t {
		parts = append(parts, fmt.Sprintf("%d) %s [%d]", o.N, o.Label, o.Votes))
	}
	return strings.Join(parts, "  ")
}

// castVote records one ballot. err = why not (closed, bad number).
func castVote(voter string, n int) error {
	now := time.Now()
	vote.Lock()
	defer vote.Unlock()
	if !vote.openLocked(now) {
		return fmt.Errorf("no vote is open")
	}
	if n < 1 || n > len(vote.options) {
		return fmt.Errorf("choose 1-%d", len(vote.options))
	}
	if _, ok := vote.ballots[voter]; !ok && len(vote.ballots) >= voteMaxBallots {
		return fmt.Errorf("vote is full")
	}
	vote.ballots[voter] = n
	return nil
}

func endVote() map[string]any {
	now := time.Now()
	vote.Lock()
	if vote.id == 0 {
		vote.Unlock()
		return map[string]any{"open": false, "id": 0}
	}
	announce := !vote.closed
	t := tallyVotes(vote.options, vote.ballots)
	if !vote.closed {
		vote.closed = true
		vote.winner = voteWinner(t)
	}
	view := vote.viewLocked(now)
	w, total := vote.winner, len(vote.ballots)
	vote.Unlock()
	if announce && w > 0 {
		log.Printf("vote: ended -- %s (%d of %d votes)", t[w-1].Label, t[w-1].Votes, total)
		if total > 0 {
			chatTwitchPost(fmt.Sprintf("🗳️ Vote over: %s wins with %d of %d votes — switching soon", t[w-1].Label, t[w-1].Votes, total))
		}
	}
	return view
}

// onTwitchVote handles "!vote" / "!vote N" from the Twitch chat. true = it
// was a vote command.
func onTwitchVote(nick, name, text string) bool {
	cmd, rest, _ := strings.Cut(strings.TrimSpace(text), " ")
	if !strings.EqualFold(cmd, "!vote") {
		return false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		vote.Lock()
		now := time.Now()
		open := vote.openLocked(now)
		ask := open && now.Sub(vote.lastAsk) >= 30*time.Second
		if ask {
			vote.lastAsk = now
		}
		t := tallyVotes(vote.options, vote.ballots)
		left := vote.ends.Sub(now)
		vote.Unlock()
		if ask {
			chatTwitchPost(fmt.Sprintf("🗳️ !vote 1-%d: %s (%s left)", len(t), voteTallyLine(t), fmtDuration(left.Round(time.Second))))
		}
		return true
	}
	n, err := strconv.Atoi(strings.TrimPrefix(rest, "#"))
	if err != nil {
		return true
	}
	if err := castVote("twitch:"+strings.ToLower(nick), n); err != nil {
		log.Printf("vote: !vote %d from %s: %v", n, name, err)
	}
	return true
}

/* ---------------------------------- HTTP ---------------------------------- */

func handleVote(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		vote.Lock()
		v := vote.viewLocked(time.Now())
		vote.Unlock()
		writeJSON(w, 200, v)
	case http.MethodPost:
		body, err := readLimited(r, 16*1024)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		var req struct {
			Title   string       `json:"title"`
			Options []VoteOption `json:"options"`
			Seconds int          `json:"seconds"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid JSON: " + err.Error()})
			return
		}
		v, err := startVote(req.Title, req.Options, req.Seconds)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, v)
	default:
		writeJSON(w, 405, map[string]string{"error": "GET or POST"})
	}
}

func handleVoteCast(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "POST"})
		return
	}
	var req struct {
		Voter string `json:"voter"`
		N     int    `json:"n"`
	}
	body, err := readLimited(r, 1024)
	if err == nil {
		err = json.Unmarshal(body, &req)
	}
	if err != nil || strings.TrimSpace(req.Voter) == "" || len(req.Voter) > 80 {
		writeJSON(w, 400, map[string]string{"error": `body must be {"voter":"...","n":1}`})
		return
	}
	if err := castVote("web:"+req.Voter, req.N); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	vote.Lock()
	v := vote.viewLocked(time.Now())
	vote.Unlock()
	writeJSON(w, 200, v)
}

func handleVoteEnd(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "POST"})
		return
	}
	writeJSON(w, 200, endVote())
}
