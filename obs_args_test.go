package main

import "testing"

func TestObsMulti(t *testing.T) {
	old := cfg.ObsArgs
	defer func() { cfg.ObsArgs = old }()
	cfg.ObsArgs = nil
	if obsMulti() {
		t.Fatal("no args must not be multi")
	}
	cfg.ObsArgs = []string{"--portable", " --MULTI "}
	if !obsMulti() {
		t.Fatal("--multi not seen")
	}
}
