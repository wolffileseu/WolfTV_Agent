package main

import (
	"testing"
	"time"
)

func TestVoteFlow(t *testing.T) {
	v, err := startVote("^1Next ^7server", []VoteOption{{Label: "Alpha | oasis", Key: "1.1.1.1:27960"}, {Label: "Beta | goldrush", Key: "2.2.2.2:27960"}, {Label: "Gamma", Key: "3.3.3.3:27960"}}, 120)
	if err != nil || v["open"] != true || v["title"] != "Next server" {
		t.Fatalf("start: %v %v", v, err)
	}
	if !onTwitchVote("Bob", "Bob", "!vote 2") || !onTwitchVote("ann", "Ann", "!vote #3") || !onTwitchVote("bob", "Bob", "!vote 3") {
		t.Fatal("vote commands not taken")
	}
	if onTwitchVote("x", "x", "hello !vote 1") || onTwitchVote("x", "x", "!voter 1") {
		t.Fatal("not a vote command")
	}
	_ = onTwitchVote("c", "C", "!vote 9") // out of range: ignored
	if err := castVote("web:abc", 1); err != nil {
		t.Fatal(err)
	}
	if err := castVote("web:abc", 7); err == nil {
		t.Fatal("bad number accepted")
	}
	r := endVote()
	w, ok := r["winner"].(VoteOption)
	if !ok || w.N != 3 || w.Votes != 2 || w.Key != "3.3.3.3:27960" || r["total"] != 3 {
		t.Fatalf("end: %+v", r)
	}
	if err := castVote("web:late", 1); err == nil {
		t.Fatal("vote after the end accepted")
	}
	if _, err := startVote("x", []VoteOption{{Label: "only"}}, 60); err == nil {
		t.Fatal("one option accepted")
	}
	if _, err := startVote("x", []VoteOption{{Label: "a"}, {Label: "b"}}, 5); err == nil {
		t.Fatal("5 s accepted")
	}
}

func TestVoteWinnerTie(t *testing.T) {
	if w := voteWinner([]VoteOption{{N: 1}, {N: 2}}); w != 1 {
		t.Fatalf("tie without votes: %d", w)
	}
	if w := voteWinner(tallyVotes([]VoteOption{{N: 1}, {N: 2}, {N: 3}}, map[string]int{"a": 2, "b": 3, "c": 3, "d": 2})); w != 2 {
		t.Fatalf("tie: %d", w)
	}
}

func TestClipWanted(t *testing.T) {
	s := ClipSettings{Enabled: true, MinScore: 9, MinIntervalSec: 120}
	h := Highlight{Score: 9, Replayable: true}
	now := time.Unix(10000, 0)
	if !clipWanted(s, h, time.Time{}, now, false) {
		t.Fatal("triple kill on camera not clipped")
	}
	for name, c := range map[string]bool{
		"off":        clipWanted(ClipSettings{MinScore: 9, MinIntervalSec: 120}, h, time.Time{}, now, false),
		"off camera": clipWanted(s, Highlight{Score: 12}, time.Time{}, now, false),
		"low score":  clipWanted(s, Highlight{Score: 6, Replayable: true}, time.Time{}, now, false),
		"too soon":   clipWanted(s, h, now.Add(-60*time.Second), now, false),
		"replay":     clipWanted(s, h, time.Time{}, now, true),
	} {
		if c {
			t.Errorf("%s: clipped", name)
		}
	}
}
