package main

import "testing"

func TestMaskSecrets(t *testing.T) {
	for in, want := range map[string]string{
		`password "geheim"; connect 1.2.3.4`: `password ****; connect 1.2.3.4`,
		`rcon_password abc`:                  `rcon_password ****`,
		`set g_password x1`:                  `set g_password ****`,
		`say hello`:                          `say hello`,
		`follow 3`:                           `follow 3`,
	} {
		if got := maskSecrets(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
