package main

import "testing"

func TestObsCmdFromPath(t *testing.T) {
	path := `C:\Stream\RTCW\obs-studio\bin\64bit\obs64.exe`
	cases := []struct {
		cmd  string
		want bool
	}{
		{`"C:\Stream\RTCW\obs-studio\bin\64bit\obs64.exe" --disable-shutdown-check --multi --portable`, true},
		{`c:/stream/rtcw/obs-studio/bin/64bit/OBS64.EXE --multi`, true},
		{`"C:\Program Files\obs-studio\bin\64bit\obs64.exe"`, false}, // the other game's OBS
		{``, false},
	}
	for _, c := range cases {
		if got := obsCmdFromPath(c.cmd, path); got != c.want {
			t.Errorf("obsCmdFromPath(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
	if obsCmdFromPath("anything", "") {
		t.Error("empty obs_path must never match")
	}
}
