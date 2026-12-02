package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

func testImage(n int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for y := n / 4; y < 3*n/4; y++ { // opaque red square, transparent margin
		for x := n / 4; x < 3*n/4; x++ {
			img.Set(x, y, color.NRGBA{255, 0, 0, 255})
		}
	}
	return img
}

func TestTrimAndDownscale(t *testing.T) {
	src := trimSquare(testImage(64), 0)
	if b := src.Bounds(); b.Dx() != 32 || b.Dy() != 32 {
		t.Fatalf("trim: got %v, want 32x32", b)
	}
	d := downscale(src, 16)
	c := d.NRGBAAt(8, 8)
	if c.R != 255 || c.A != 255 || c.G != 0 {
		t.Fatalf("downscaled colour %v", c)
	}
}

func TestDIBLayout(t *testing.T) {
	d := dib(downscale(testImage(64), 16))
	if want := 40 + 16*16*4 + 4*16; len(d) != want {
		t.Fatalf("dib size %d, want %d", len(d), want)
	}
	if h := int32(binary.LittleEndian.Uint32(d[8:])); h != 32 {
		t.Fatalf("dib height %d, want 2*16", h)
	}
}

// The COFF object: AMD64, one .rsrc section, one relocation per resource
// (RT_ICON per size + one RT_GROUP_ICON), every data entry inside the section.
func TestBuildSyso(t *testing.T) {
	icons := []iconImage{{256, []byte("\x89PNGfake")}, {16, bytes.Repeat([]byte{1}, 100)}}
	obj := buildSyso(icons)
	le := binary.LittleEndian
	if m := le.Uint16(obj[0:]); m != imageFileMachineAMD64 {
		t.Fatalf("machine %#x", m)
	}
	if n := le.Uint16(obj[2:]); n != 1 {
		t.Fatalf("sections %d", n)
	}
	if string(bytes.TrimRight(obj[20:28], "\x00")) != ".rsrc" {
		t.Fatalf("section name %q", obj[20:28])
	}
	secSize := int(le.Uint32(obj[20+16:]))
	if nrel := le.Uint16(obj[20+32:]); int(nrel) != len(icons)+1 {
		t.Fatalf("relocations %d, want %d", nrel, len(icons)+1)
	}
	sec := obj[60 : 60+secSize]
	relocPtr := int(le.Uint32(obj[20+24:]))
	for i := 0; i < len(icons)+1; i++ {
		at := int(le.Uint32(obj[relocPtr+i*10:]))
		off, size := int(le.Uint32(sec[at:])), int(le.Uint32(sec[at+4:]))
		if off+size > secSize {
			t.Fatalf("data entry %d points outside the section (%d+%d > %d)", i, off, size, secSize)
		}
	}
}
