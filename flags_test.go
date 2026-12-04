package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// tga builds a 2x2 TGA: type 2 or 10 (RLE), 24 bits, bottom-up.
func tga(rle bool) []byte {
	h := make([]byte, 18)
	h[2] = 2
	if rle {
		h[2] = 10
	}
	h[12], h[14], h[16] = 2, 2, 24
	// bottom row: red, red; top row: blue, green (BGR)
	if rle {
		return append(h, 0x81, 0, 0, 255, 0x01, 255, 0, 0, 0, 255, 0)
	}
	return append(h, 0, 0, 255, 0, 0, 255, 255, 0, 0, 0, 255, 0)
}

func TestDecodeTGA(t *testing.T) {
	for _, rle := range []bool{false, true} {
		img, err := decodeTGA(tga(rle))
		if err != nil {
			t.Fatalf("rle %v: %v", rle, err)
		}
		if r, _, _, _ := img.At(0, 1).RGBA(); r>>8 != 255 {
			t.Fatalf("rle %v: bottom-left not red", rle)
		}
		if _, _, b, _ := img.At(0, 0).RGBA(); b>>8 != 255 {
			t.Fatalf("rle %v: top-left not blue", rle)
		}
		if _, g, _, _ := img.At(1, 0).RGBA(); g>>8 != 255 {
			t.Fatalf("rle %v: top-right not green", rle)
		}
	}
	for _, bad := range [][]byte{nil, make([]byte, 18), append(tga(false)[:18], 1, 2, 3)} {
		if _, err := decodeTGA(bad); err == nil {
			t.Fatalf("bad tga %v accepted", bad)
		}
	}
	rleShort := tga(true)
	if _, err := decodeTGA(rleShort[:len(rleShort)-2]); err == nil {
		t.Fatal("short rle accepted")
	}
}

func TestFlagFromPak(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "etmain"), 0o755)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, _ := zw.Create("gfx/limbo/flag_axis.tga")
	f.Write(tga(false))
	zw.Close()
	os.WriteFile(filepath.Join(dir, "etmain", "pak0.pk3"), buf.Bytes(), 0o644)

	old := cfg
	defer func() { cfg = old; flagCache.Lock(); flagCache.png = nil; flagCache.Unlock() }()
	cfg.EtPath = filepath.Join(dir, "wolftv")
	cfg.EtArgs = nil
	b, err := flagPNG("axis")
	if err != nil || !bytes.HasPrefix(b, []byte("\x89PNG")) {
		t.Fatalf("axis: %v", err)
	}
	if _, err := flagPNG("allies"); err == nil {
		t.Fatal("allies found in a pak without it")
	}
}
