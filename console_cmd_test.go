package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func withTestInstance(t *testing.T) {
	t.Helper()
	oldSt, oldTok := st, cfg.Token
	st = &instance{name: "live", directs: true}
	cfg.Token = "console-test-token-0123456789"
	t.Cleanup(func() { st, cfg.Token = oldSt, oldTok })
}

func run(line string) string {
	var b syncBuf
	runConsoleCommand(line, &b)
	return b.String()
}

func TestConsoleBasicCommands(t *testing.T) {
	withTestInstance(t)
	if out := run("help"); !strings.Contains(out, "follow <slot>") || !strings.Contains(out, "stop yes") {
		t.Fatalf("help:\n%s", out)
	}
	if out := run("VERSION"); !strings.Contains(out, version) {
		t.Fatalf("version: %q", out)
	}
	if out := run("frobnicate"); !strings.Contains(out, "unknown command") {
		t.Fatalf("unknown: %q", out)
	}
	if out := run("follow x"); !strings.Contains(out, "usage: follow") {
		t.Fatalf("follow usage: %q", out)
	}
}

// "stop" must need an explicit confirmation -- a typo must not end the broadcast.
func TestConsoleStopNeedsConfirmation(t *testing.T) {
	withTestInstance(t)
	st.desired = true
	if out := run("stop"); !strings.Contains(out, "stop yes") {
		t.Fatalf("stop without yes: %q", out)
	}
	if !st.desired {
		t.Fatal("bare 'stop' must not stop anything")
	}
}

// Commands go through the real handlers: exec without a pipeline reports the
// handler's own error.
func TestConsoleExecUsesHandler(t *testing.T) {
	withTestInstance(t)
	out := run("exec snd_restart")
	if !strings.Contains(out, "pipeline not connected") || !strings.Contains(out, "503") {
		t.Fatalf("exec without pipe: %q", out)
	}
}

func TestConsoleStatus(t *testing.T) {
	withTestInstance(t)
	st.desired = true
	st.currentServer = "1.2.3.4:27960"
	st.tele.Map = "oasis"
	st.tele.State = "active"
	out := run("status")
	for _, want := range []string{"agent", "broadcast ON", "1.2.3.4:27960", "map oasis", "pipeline  DOWN"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status lacks %q:\n%s", want, out)
		}
	}
}

// The input loop reads lines, skips blanks and runs each command.
func TestConsoleInputLoop(t *testing.T) {
	withTestInstance(t)
	var b syncBuf
	old := consoleOut
	consoleOut = &b
	t.Cleanup(func() { consoleOut = old })

	consoleInputLoop(strings.NewReader("version\n\n  help  \n"))
	deadline := time.Now().Add(3 * time.Second)
	for {
		out := b.String()
		if strings.Contains(out, version) && strings.Contains(out, "Commands") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("commands not executed:\n%s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTitleText(t *testing.T) {
	cases := []struct {
		in   titleInfo
		want []string
	}{
		{titleInfo{}, []string{"IDLE", "OBS DOWN"}},
		{titleInfo{desired: true, etRunning: true, pipeUp: true, state: "active", mapName: "oasis",
			server: "1.2.3.4:27960", obsUp: true, streaming: true},
			[]string{"LIVE", "oasis @ 1.2.3.4:27960", "streaming"}},
		{titleInfo{desired: true, etRunning: true, pipeUp: true, state: "downloading", percent: 42, obsUp: true},
			[]string{"DOWNLOADING 42%", "not streaming"}},
		{titleInfo{desired: true, etRunning: true, pipeUp: false, obsUp: true}, []string{"PIPE DOWN"}},
		{titleInfo{desired: true, etRunning: false}, []string{"ET DOWN"}},
		{titleInfo{desired: true, etRunning: true, pipeUp: true, replay: true, state: "active"}, []string{"REPLAY"}},
		{titleInfo{stale: true}, []string{"(busy)"}},
	}
	for _, c := range cases {
		got := titleText(c.in)
		if !strings.HasPrefix(got, "WolfTV Agent "+version) {
			t.Fatalf("title %q lacks prefix", got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("titleText(%+v) = %q, want %q in it", c.in, got, w)
			}
		}
	}
}

// Both config templates and the Linux example must parse and validate.
func TestConfigTemplatesParse(t *testing.T) {
	for _, goos := range []string{"windows", "linux"} {
		c, err := parseConfigBytes([]byte(defaultConfigFor(goos)), false)
		if err != nil {
			t.Fatalf("%s template: %v", goos, err)
		}
		if goos == "linux" && (strings.Contains(c.EtPath, `\`) || strings.HasSuffix(c.EtExeName, ".exe")) {
			t.Fatalf("linux template has Windows paths: %q %q", c.EtPath, c.EtExeName)
		}
	}
	for _, f := range []string{"config.example.json", "config.example.linux.json"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseConfigBytes(b, false); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}
