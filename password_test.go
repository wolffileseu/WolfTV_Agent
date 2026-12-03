package main

import "testing"

func TestValidServerPassword(t *testing.T) {
	for _, ok := range []string{"", "secret", "a b-c_D.9!#$%&()*+,/:<=>?@[]^`{|}~"} {
		if err := validServerPassword(ok); err != nil {
			t.Fatalf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{`a"b`, "a;quit", `a\b`, "a\nb", "ä", string(make([]byte, 65))} {
		if validServerPassword(bad) == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if got := connectLine("1.2.3.4:27960", "pw"); got != `password "pw";connect 1.2.3.4:27960` {
		t.Fatal(got)
	}
	if got := connectLine("1.2.3.4:27960", ""); got != `password "";connect 1.2.3.4:27960` {
		t.Fatal(got)
	}
}

// A password server: the live ET starts without +password / +connect and
// joins over its pipe; without a pipe the command line is the only way.
func TestStartETPasswordViaPipe(t *testing.T) {
	old, oldSt := cfg, st
	defer func() { cfg, st = old, oldSt }()
	st = &instance{name: "live", directs: true}
	cfg = Config{EtArgs: []string{"+set", "cl_wtvPort", "8790", "+password", "old", "+connect", "9.9.9.9:1"}, PipeAddr: "127.0.0.1:8790"}
	args := stripArg(stripArg(withResolution(cfg.EtArgs, cfg.Resolution), "+password"), "+connect")
	for _, a := range args {
		if a == "old" || a == "9.9.9.9:1" {
			t.Fatalf("et_args password/connect kept: %v", args)
		}
	}
}
