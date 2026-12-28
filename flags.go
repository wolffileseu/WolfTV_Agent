package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

// GET /flag?team=axis|allies: the game's own team flag (the one the HUD draws
// next to "Following ..."), gfx/limbo/flag_<team>.tga from this machine's
// etmain/pak0.pk3, as PNG. The panel overlay's name bar shows it. The picture
// is read from the player's own game data at run time and never shipped with
// WolfTV (it belongs to the original game).

var flagFiles = map[string]string{
	"axis":   "gfx/limbo/flag_axis.tga",
	"allies": "gfx/limbo/flag_allied.tga",
}

var flagCache struct {
	sync.Mutex
	png map[string][]byte
}

func handleFlag(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	team := r.URL.Query().Get("team")
	if _, ok := flagFiles[team]; !ok {
		writeJSON(w, 400, map[string]string{"error": "team must be axis or allies"})
		return
	}
	b, err := flagPNG(team)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "flag: " + err.Error()})
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=86400")
	_, _ = w.Write(b)
}

func flagPNG(team string) ([]byte, error) {
	flagCache.Lock()
	defer flagCache.Unlock()
	if b, ok := flagCache.png[team]; ok {
		return b, nil
	}
	if cfg.Game == GameRTCW {
		// RTCW's own flag images are the period flags (ui_mp/assets/ger_flag.tga
		// carries a swastika, unlawful to show in Germany and elsewhere): never
		// served -- the panel draws its own flag instead.
		return nil, errors.New("no flags for rtcw")
	}
	var lastErr error = errors.New("pak0.pk3 not found")
	for _, pak := range pak0Candidates() {
		img, err := tgaFromZip(pak, flagFiles[team])
		if err != nil {
			if !os.IsNotExist(err) {
				lastErr = err
			}
			continue
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
		if flagCache.png == nil {
			flagCache.png = map[string][]byte{}
		}
		flagCache.png[team] = buf.Bytes()
		return buf.Bytes(), nil
	}
	return nil, lastErr
}

// pak0Candidates: etmain/pak0.pk3 under the game's base path (fs_basepath in
// et_args, else the folder of et_path) and its home path.
func pak0Candidates() []string {
	var dirs []string
	if v := argValue(cfg.EtArgs, "fs_basepath"); v != "" {
		dirs = append(dirs, v)
	}
	if cfg.EtPath != "" {
		dirs = append(dirs, filepath.Dir(cfg.EtPath))
	}
	if v := argValue(cfg.EtArgs, "fs_homepath"); v != "" {
		dirs = append(dirs, v)
	}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		out = append(out, filepath.Join(d, "etmain", "pak0.pk3"))
	}
	return out
}

func tgaFromZip(pak, name string) (image.Image, error) {
	zr, err := zip.OpenReader(pak)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		if f.UncompressedSize64 > 4<<20 {
			return nil, fmt.Errorf("%s: too large", name)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, 4<<20))
		if err != nil {
			return nil, err
		}
		return decodeTGA(b)
	}
	return nil, fmt.Errorf("%s: no %s", filepath.Base(pak), name)
}

// decodeTGA reads true-colour TGA (type 2, or 10 = RLE), 24 or 32 bits.
func decodeTGA(b []byte) (image.Image, error) {
	if len(b) < 18 {
		return nil, errors.New("tga: short header")
	}
	idLen, cmapType, typ := int(b[0]), b[1], b[2]
	w, h := int(b[12])|int(b[13])<<8, int(b[14])|int(b[15])<<8
	bpp, desc := int(b[16]), b[17]
	if cmapType != 0 || (typ != 2 && typ != 10) || (bpp != 24 && bpp != 32) {
		return nil, fmt.Errorf("tga: unsupported (type %d, %d bits)", typ, bpp)
	}
	if w <= 0 || h <= 0 || w > 1024 || h > 1024 {
		return nil, fmt.Errorf("tga: bad size %dx%d", w, h)
	}
	px := bpp / 8
	data := b[18:]
	if idLen > len(data) {
		return nil, errors.New("tga: short id")
	}
	data = data[idLen:]
	raw := make([]byte, 0, w*h*px)
	if typ == 2 {
		if len(data) < w*h*px {
			return nil, errors.New("tga: short data")
		}
		raw = append(raw, data[:w*h*px]...)
	} else {
		for i := 0; len(raw) < w*h*px; {
			if i >= len(data) {
				return nil, errors.New("tga: short rle data")
			}
			c := int(data[i])
			i++
			n := c&0x7f + 1
			if c&0x80 != 0 { // run of one pixel
				if i+px > len(data) {
					return nil, errors.New("tga: short rle run")
				}
				for k := 0; k < n; k++ {
					raw = append(raw, data[i:i+px]...)
				}
				i += px
			} else {
				if i+n*px > len(data) {
					return nil, errors.New("tga: short rle packet")
				}
				raw = append(raw, data[i:i+n*px]...)
				i += n * px
			}
		}
		raw = raw[:w*h*px]
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	topDown := desc&0x20 != 0
	for y := 0; y < h; y++ {
		sy := h - 1 - y // bottom-up is the default
		if topDown {
			sy = y
		}
		for x := 0; x < w; x++ {
			o := (sy*w + x) * px
			a := uint8(255)
			if px == 4 {
				a = raw[o+3]
			}
			img.SetNRGBA(x, y, color.NRGBA{R: raw[o+2], G: raw[o+1], B: raw[o], A: a})
		}
	}
	return img, nil
}
