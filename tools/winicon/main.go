// Command winicon turns a square PNG into a Windows resource object
// (rsrc_windows_amd64.syso) carrying the application icon. The Go toolchain
// links any *.syso in the main package automatically, so a Windows build of
// the agent shows this icon in Explorer, the taskbar and the console window.
//
// Standard library only (no third-party resource tool). Regenerate with:
//
//	go generate ./...        (see winicon.go in the main package)
//
// Output: RT_ICON entries at 16/24/32/48/64/128 px (32-bit DIB) and 256 px
// (PNG-compressed, as Windows expects for 256), plus one RT_GROUP_ICON (ID 1).
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"
	"sort"
)

var sizes = []int{256, 128, 64, 48, 32, 24, 16}

func main() {
	in := flag.String("in", "", "source PNG (square, ideally 1024x1024)")
	out := flag.String("out", "rsrc_windows_amd64.syso", "output .syso")
	flag.Parse()
	if *in == "" {
		log.Fatal("winicon: -in is required")
	}
	f, err := os.Open(*in)
	if err != nil {
		log.Fatal(err)
	}
	src, err := png.Decode(f)
	f.Close()
	if err != nil {
		log.Fatal(err)
	}
	b := src.Bounds()
	if b.Dx() != b.Dy() {
		log.Fatalf("winicon: source must be square, got %dx%d", b.Dx(), b.Dy())
	}
	// Trim the transparent margin (keeping the image square with a little
	// air), so the artwork fills the small 16/24/32 px sizes.
	src = trimSquare(src, 0.04)

	var icons []iconImage
	for _, s := range sizes {
		img := downscale(src, s)
		var data []byte
		if s >= 256 {
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				log.Fatal(err)
			}
			data = buf.Bytes()
		} else {
			data = dib(img)
		}
		icons = append(icons, iconImage{size: s, data: data})
	}
	obj := buildSyso(icons)
	if err := os.WriteFile(*out, obj, 0644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("winicon: wrote %s (%d bytes, %d icon sizes)\n", *out, len(obj), len(icons))
}

type iconImage struct {
	size int
	data []byte
}

// downscale resizes src to s x s by exact area averaging in premultiplied
// alpha (no dark fringes around transparent edges).
func downscale(src image.Image, s int) *image.NRGBA {
	b := src.Bounds()
	n := b.Dx()
	// premultiplied float copy of the source
	pr := make([]float64, n*n*4)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			r, g, bb, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA() // already premultiplied, 16-bit
			i := (y*n + x) * 4
			pr[i], pr[i+1], pr[i+2], pr[i+3] = float64(r), float64(g), float64(bb), float64(a)
		}
	}
	scale := float64(n) / float64(s)
	dst := image.NewNRGBA(image.Rect(0, 0, s, s))
	for dy := 0; dy < s; dy++ {
		y0, y1 := float64(dy)*scale, float64(dy+1)*scale
		for dx := 0; dx < s; dx++ {
			x0, x1 := float64(dx)*scale, float64(dx+1)*scale
			var acc [4]float64
			var wsum float64
			for sy := int(y0); float64(sy) < y1 && sy < n; sy++ {
				wy := overlap(float64(sy), y0, y1)
				for sx := int(x0); float64(sx) < x1 && sx < n; sx++ {
					w := wy * overlap(float64(sx), x0, x1)
					i := (sy*n + sx) * 4
					acc[0] += pr[i] * w
					acc[1] += pr[i+1] * w
					acc[2] += pr[i+2] * w
					acc[3] += pr[i+3] * w
					wsum += w
				}
			}
			a := acc[3] / wsum
			o := dst.PixOffset(dx, dy)
			if a > 0 {
				// un-premultiply, 16-bit -> 8-bit
				dst.Pix[o+0] = clamp8(acc[0] / wsum / a * 255)
				dst.Pix[o+1] = clamp8(acc[1] / wsum / a * 255)
				dst.Pix[o+2] = clamp8(acc[2] / wsum / a * 255)
				dst.Pix[o+3] = clamp8(a / 257)
			}
		}
	}
	return dst
}

// trimSquare crops src to the square around its non-transparent pixels plus
// pad (fraction of that square) on each side, centred.
func trimSquare(src image.Image, pad float64) image.Image {
	b := src.Bounds()
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, b.Min.X-1, b.Min.Y-1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := src.At(x, y).RGBA(); a > 0x0800 {
				minX, minY = min(minX, x), min(minY, y)
				maxX, maxY = max(maxX, x), max(maxY, y)
			}
		}
	}
	if maxX < minX {
		return src // fully transparent: leave alone
	}
	side := max(maxX-minX+1, maxY-minY+1)
	side += 2 * int(float64(side)*pad)
	cx, cy := (minX+maxX+1)/2, (minY+maxY+1)/2
	r := image.Rect(cx-side/2, cy-side/2, cx-side/2+side, cy-side/2+side)
	dst := image.NewNRGBA(image.Rect(0, 0, side, side)) // outside the source stays transparent
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			p := image.Pt(r.Min.X+x, r.Min.Y+y)
			if p.In(b) {
				dst.Set(x, y, src.At(p.X, p.Y))
			}
		}
	}
	return dst
}

// overlap is how much of the unit pixel [p, p+1) lies inside [lo, hi).
func overlap(p, lo, hi float64) float64 {
	a, b := p, p+1
	if lo > a {
		a = lo
	}
	if hi < b {
		b = hi
	}
	if b <= a {
		return 0
	}
	return b - a
}

func clamp8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

// dib encodes a 32-bit icon bitmap: BITMAPINFOHEADER (height doubled for the
// XOR+AND pair), bottom-up BGRA pixels, then an all-zero 1-bpp AND mask (the
// alpha channel carries transparency).
func dib(img *image.NRGBA) []byte {
	s := img.Bounds().Dx()
	var buf bytes.Buffer
	le := binary.LittleEndian
	hdr := struct {
		Size                          uint32
		Width, Height                 int32
		Planes, BitCount              uint16
		Compression, SizeImage        uint32
		XPels, YPels, ClrUsed, ClrImp int32
	}{40, int32(s), int32(2 * s), 1, 32, 0, uint32(s * s * 4), 0, 0, 0, 0}
	_ = binary.Write(&buf, le, hdr)
	for y := s - 1; y >= 0; y-- {
		for x := 0; x < s; x++ {
			o := img.PixOffset(x, y)
			buf.Write([]byte{img.Pix[o+2], img.Pix[o+1], img.Pix[o+0], img.Pix[o+3]})
		}
	}
	maskRow := ((s + 31) / 32) * 4
	buf.Write(make([]byte, maskRow*s))
	return buf.Bytes()
}

/* ---------------------------- COFF / .rsrc ---------------------------- */

const (
	rtIcon      = 3
	rtGroupIcon = 14
	langNeutral = 0x0409 // en-US, what resource compilers emit by default

	imageFileMachineAMD64 = 0x8664
	imageRelAMD64Addr32NB = 0x0003
	scnCntInitData        = 0x00000040
	scnMemRead            = 0x40000000
)

type resEntry struct {
	typ, id uint32
	data    []byte
}

func groupIcon(icons []iconImage) []byte {
	var buf bytes.Buffer
	le := binary.LittleEndian
	_ = binary.Write(&buf, le, []uint16{0, 1, uint16(len(icons))})
	for i, ic := range icons {
		wh := uint8(ic.size)
		if ic.size >= 256 {
			wh = 0 // 0 means 256
		}
		buf.Write([]byte{wh, wh, 0, 0})
		_ = binary.Write(&buf, le, uint16(1))  // planes
		_ = binary.Write(&buf, le, uint16(32)) // bit count
		_ = binary.Write(&buf, le, uint32(len(ic.data)))
		_ = binary.Write(&buf, le, uint16(i+1)) // RT_ICON id
	}
	return buf.Bytes()
}

func align(n, a int) int { return (n + a - 1) / a * a }

// buildSyso lays out a .rsrc section (three-level directory: type -> id ->
// language -> data entry) and wraps it in a COFF object the Go linker accepts.
// Each data entry's OffsetToData is an image-relative address, so it carries an
// ADDR32NB relocation against the section symbol.
func buildSyso(icons []iconImage) []byte {
	var entries []resEntry
	for i, ic := range icons {
		entries = append(entries, resEntry{rtIcon, uint32(i + 1), ic.data})
	}
	entries = append(entries, resEntry{rtGroupIcon, 1, groupIcon(icons)})

	// group by type, sorted by type then id (directory entries must be sorted)
	byType := map[uint32][]resEntry{}
	var types []uint32
	for _, e := range entries {
		if _, ok := byType[e.typ]; !ok {
			types = append(types, e.typ)
		}
		byType[e.typ] = append(byType[e.typ], e)
	}
	sort.Slice(types, func(i, j int) bool { return types[i] < types[j] })

	const dirHdr, dirEnt, dataEnt = 16, 8, 16
	// sizes of each directory level
	rootSize := dirHdr + dirEnt*len(types)
	idDirsSize := 0
	for _, t := range types {
		idDirsSize += dirHdr + dirEnt*len(byType[t])
	}
	langDirsSize := len(entries) * (dirHdr + dirEnt)
	dataEntOff := rootSize + idDirsSize + langDirsSize
	rawOff := align(dataEntOff+dataEnt*len(entries), 8)

	sec := &bytes.Buffer{}
	le := binary.LittleEndian
	w := func(v any) { _ = binary.Write(sec, le, v) }
	dir := func(nID int) {
		w(uint32(0))
		w(uint32(0))
		w(uint16(0))
		w(uint16(0))
		w(uint16(0))
		w(uint16(nID))
	}

	// root
	dir(len(types))
	idDirOff := rootSize
	for _, t := range types {
		w(t)
		w(uint32(0x80000000 | idDirOff))
		idDirOff += dirHdr + dirEnt*len(byType[t])
	}
	// id level
	langOff := rootSize + idDirsSize
	ordered := []resEntry{}
	for _, t := range types {
		es := byType[t]
		sort.Slice(es, func(i, j int) bool { return es[i].id < es[j].id })
		dir(len(es))
		for _, e := range es {
			w(e.id)
			w(uint32(0x80000000 | langOff))
			langOff += dirHdr + dirEnt
			ordered = append(ordered, e)
		}
	}
	// language level -> data entries
	for i := range ordered {
		dir(1)
		w(uint32(langNeutral))
		w(uint32(dataEntOff + i*dataEnt))
	}
	// data entries (OffsetToData relocated)
	var relocs []uint32
	off := rawOff
	for _, e := range ordered {
		relocs = append(relocs, uint32(sec.Len()))
		w(uint32(off))
		w(uint32(len(e.data)))
		w(uint32(0))
		w(uint32(0))
		off = align(off+len(e.data), 8)
	}
	sec.Write(make([]byte, rawOff-sec.Len()))
	for _, e := range ordered {
		sec.Write(e.data)
		sec.Write(make([]byte, align(sec.Len(), 8)-sec.Len()))
	}

	// COFF: file header (20) + one section header (40) + data + relocs + symbols + string table
	const fileHdr, secHdr, relocSize, symSize = 20, 40, 10, 18
	dataPtr := fileHdr + secHdr
	relocPtr := dataPtr + sec.Len()
	symPtr := relocPtr + relocSize*len(relocs)

	obj := &bytes.Buffer{}
	ow := func(v any) { _ = binary.Write(obj, le, v) }
	ow(uint16(imageFileMachineAMD64))
	ow(uint16(1)) // sections
	ow(uint32(0)) // timestamp: reproducible
	ow(uint32(symPtr))
	ow(uint32(1)) // symbols
	ow(uint16(0)) // optional header
	ow(uint16(0)) // characteristics

	name := [8]byte{'.', 'r', 's', 'r', 'c'}
	obj.Write(name[:])
	ow(uint32(0)) // virtual size
	ow(uint32(0)) // virtual address
	ow(uint32(sec.Len()))
	ow(uint32(dataPtr))
	ow(uint32(relocPtr))
	ow(uint32(0)) // line numbers
	ow(uint16(len(relocs)))
	ow(uint16(0))
	ow(uint32(scnCntInitData | scnMemRead))

	obj.Write(sec.Bytes())
	for _, r := range relocs {
		ow(r)         // offset in section
		ow(uint32(0)) // symbol index: the section symbol
		ow(uint16(imageRelAMD64Addr32NB))
	}
	// section symbol ".rsrc"
	obj.Write(name[:])
	ow(uint32(0))    // value
	ow(int16(1))     // section number
	ow(uint16(0))    // type
	obj.WriteByte(3) // storage class: STATIC
	obj.WriteByte(0) // aux symbols
	ow(uint32(4))    // empty string table (size field only)
	return obj.Bytes()
}
