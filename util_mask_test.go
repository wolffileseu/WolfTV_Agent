package main

import "testing"

func TestMaskSecrets(t *testing.T) {
	for in, want := range map[string]string{
		`password "geheim"; connect 1.2.3.4`: `password ****; connect 1.2.3.4`,
		`rcon_password abc`:                  `rcon_password ****`,
		`set g_password x1`:                  `set g_password ****`,
		`say hello`:                          `say hello`,
		`follow 3`:                           `follow 3`,
		`tv connect 1.2.3.4:27960 mpw gpw`:   `tv connect 1.2.3.4:27960 ****`,
		`ref secret`:                         `ref ****`,
		`rcon pw kick all`:                   `rcon **** kick all`,
	} {
		if got := maskSecrets(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestValidPipeToken(t *testing.T) {
	if !validPipeToken("0123456789abcdef0123456789abcdef") || validPipeToken("short") || validPipeToken("0123456789ABCDEF0123456789abcdef") {
		t.Fatal("validPipeToken")
	}
}
