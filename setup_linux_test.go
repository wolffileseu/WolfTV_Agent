//go:build linux

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The first ET:Legacy start runs preset_high.cfg (far too heavy for software
// rendering) unless com_recommendedSet is 1.
func TestHeadlessArgsKeepLowSettings(t *testing.T) {
	a := strings.Join(headlessETArgs("/opt/wolftv/home", 30), " ")
	for _, want := range []string{"+set com_recommendedSet 1", "+set com_maxfps 30", "+set r_picmip 2", "+set s_initsound 0", "+set cl_wtvPort 8790",
		"+set b_backupcvars 0", "+set snaps 40", "+set rate 90000"} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in %s", want, a)
		}
	}
}

func TestExtractTarGzStripsTopAndRefusesEscape(t *testing.T) {
	mk := func(files map[string]string) *bytes.Buffer {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		tw := tar.NewWriter(gz)
		for n, c := range files {
			_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0755, Size: int64(len(c)), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte(c))
		}
		tw.Close()
		gz.Close()
		return &b
	}
	dir := t.TempDir()
	if err := extractTarGz(mk(map[string]string{"WolfTV-1.4.0/wolftv.x86_64": "bin", "WolfTV-1.4.0/legacy/a.pk3": "pk3"}), dir); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "legacy", "a.pk3")); err != nil || string(b) != "pk3" {
		t.Fatalf("top folder not stripped: %v", err)
	}
	if err := extractTarGz(mk(map[string]string{"x/../../evil": "x", "y": "y"}), t.TempDir()); err == nil {
		t.Fatal("path escape accepted")
	}
}

func TestHeadlessWindowOffset(t *testing.T) {
	if x, y := etWindowOffset(headlessETArgs("/h", 30)); x != 1 || y != 1 {
		t.Fatalf("headless window offset %d,%d", x, y)
	}
}
