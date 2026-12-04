package main

/* -------------------- the picture without OBS (ffmpeg mode) --------------------
 *
 * What OBS scenes and the browser overlay do, done by the agent itself:
 *
 *   scenes   live / replay / standby: on Linux the agent raises the right
 *            window on the virtual screen (screen_linux.go); ffmpeg keeps
 *            recording the same rectangle. The standby picture also covers
 *            the gaps -- ET between servers, ET restarting, broadcast stopped.
 *   overlay  ffmpeg draws two text boxes (server + map, the followed player)
 *            from small text files it re-reads every frame, plus the logo.
 *
 * Files live in <agent dir>/overlay/. Own pictures: put logo.png and/or
 * standby.png (any size) and font.ttf next to config.json.
 */

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed assets/logo.png
var builtinLogo []byte

const standbyWindowTitle = "WolfTV-Standby"

func agentDir() string   { return filepath.Dir(configPath) }
func overlayDir() string { return filepath.Join(agentDir(), "overlay") }

// overlayOn / logoOn: panel settings (stream.json), on by default.
func overlayOn() bool {
	sset.Lock()
	defer sset.Unlock()
	return sset.cur.Overlay != "off"
}

func logoOn() bool {
	sset.Lock()
	defer sset.Unlock()
	return sset.cur.Logo != "off"
}

/* --------------------------------- images --------------------------------- */

func loadPNG(path string, fallback []byte) image.Image {
	if b, err := os.ReadFile(path); err == nil {
		if img, err := png.Decode(bytes.NewReader(b)); err == nil {
			return img
		}
		log.Printf("overlay: %s is not a PNG -- using the built-in picture", path)
	}
	if fallback == nil {
		return nil
	}
	img, _ := png.Decode(bytes.NewReader(fallback))
	return img
}

func logoImage() image.Image { return loadPNG(filepath.Join(agentDir(), "logo.png"), builtinLogo) }

// standbyImageGeneration changes when the user's pictures change, so the
// standby window is redrawn.
func standbyImageGeneration() int {
	g := 0
	for _, n := range []string{"standby.png", "logo.png"} {
		if fi, err := os.Stat(filepath.Join(agentDir(), n)); err == nil {
			g += int(fi.ModTime().Unix()%1000000) + int(fi.Size()%1000)
		}
	}
	return g
}

// scaleOver draws src scaled into r of dst (area average, alpha blended).
func scaleOver(dst *image.RGBA, r image.Rectangle, src image.Image) {
	sb := src.Bounds()
	s := image.NewRGBA(image.Rect(0, 0, sb.Dx(), sb.Dy()))
	draw.Draw(s, s.Bounds(), src, sb.Min, draw.Src) // premultiplied
	sw, sh, rw, rh := sb.Dx(), sb.Dy(), r.Dx(), r.Dy()
	if sw == 0 || sh == 0 || rw <= 0 || rh <= 0 {
		return
	}
	clip := r.Intersect(dst.Bounds())
	for dy := clip.Min.Y; dy < clip.Max.Y; dy++ {
		y0 := (dy - r.Min.Y) * sh / rh
		y1 := (dy - r.Min.Y + 1) * sh / rh
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for dx := clip.Min.X; dx < clip.Max.X; dx++ {
			x0 := (dx - r.Min.X) * sw / rw
			x1 := (dx - r.Min.X + 1) * sw / rw
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var cr, cg, cb, ca, n int
			for y := y0; y < y1 && y < sh; y++ {
				p := s.Pix[y*s.Stride+x0*4:]
				for x := x0; x < x1 && x < sw; x++ {
					cr += int(p[0])
					cg += int(p[1])
					cb += int(p[2])
					ca += int(p[3])
					p = p[4:]
					n++
				}
			}
			if n == 0 {
				continue
			}
			cr, cg, cb, ca = cr/n, cg/n, cb/n, ca/n
			o := dst.PixOffset(dx, dy)
			inv := 255 - ca
			dst.Pix[o] = uint8(cr + int(dst.Pix[o])*inv/255)
			dst.Pix[o+1] = uint8(cg + int(dst.Pix[o+1])*inv/255)
			dst.Pix[o+2] = uint8(cb + int(dst.Pix[o+2])*inv/255)
			dst.Pix[o+3] = uint8(ca + int(dst.Pix[o+3])*inv/255)
		}
	}
}

// fitRect: the largest rectangle with src's aspect inside (contain) or
// covering (cover) a w x h area, centred.
func fitRect(sw, sh, w, h int, cover bool) image.Rectangle {
	if sw <= 0 || sh <= 0 {
		return image.Rect(0, 0, w, h)
	}
	rw, rh := w, sh*w/sw
	if (rh > h) != cover {
		rh, rw = h, sw*h/sh
	}
	x, y := (w-rw)/2, (h-rh)/2
	return image.Rect(x, y, x+rw, y+rh)
}

// standbyImage: the user's standby.png covering the screen, else the logo
// centred on a dark background.
func standbyImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{11, 13, 18, 255}}, image.Point{}, draw.Src)
	if sb := loadPNG(filepath.Join(agentDir(), "standby.png"), nil); sb != nil {
		b := sb.Bounds()
		scaleOver(img, fitRect(b.Dx(), b.Dy(), w, h, true), sb)
		return img
	}
	if lg := logoImage(); lg != nil {
		b := lg.Bounds()
		r := fitRect(b.Dx(), b.Dy(), w*45/100, h*45/100, false)
		scaleOver(img, r.Add(image.Pt((w-w*45/100)/2, (h-h*45/100)/2)), lg)
	}
	return img
}

/* ------------------------- ffmpeg overlay (drawtext) ------------------------ */

// fontCandidates: a bold sans font ffmpeg can load by path.
func fontCandidates() []string {
	c := []string{filepath.Join(agentDir(), "font.ttf")}
	if runtime.GOOS == "windows" {
		win := os.Getenv("WINDIR")
		if win == "" {
			win = `C:\Windows`
		}
		for _, f := range []string{"segoeuib.ttf", "arialbd.ttf", "arial.ttf"} {
			c = append(c, filepath.Join(win, "Fonts", f))
		}
		return c
	}
	for _, d := range []string{"/usr/share/fonts/truetype/dejavu", "/usr/share/fonts/dejavu", "/usr/share/fonts/TTF",
		"/usr/share/fonts/dejavu-sans-fonts", "/usr/share/fonts/truetype"} {
		c = append(c, filepath.Join(d, "DejaVuSans-Bold.ttf"), filepath.Join(d, "DejaVuSans.ttf"))
	}
	c = append(c, "/usr/share/fonts/truetype/liberation/LiberationSans-Bold.ttf",
		"/usr/share/fonts/liberation-sans/LiberationSans-Bold.ttf")
	if m, _ := filepath.Glob("/usr/share/fonts/*/*.ttf"); len(m) > 0 {
		c = append(c, m...)
	}
	if m, _ := filepath.Glob("/usr/share/fonts/*/*/*.ttf"); len(m) > 0 {
		c = append(c, m...)
	}
	return c
}

func copySmallFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0644)
}

// overlayParts is what ffmpegArgs adds to the picture.
type overlayParts struct {
	Text bool // top.txt / bottom.txt with font.ttf
	Logo bool // logo.png
	H    int  // stream height (sizes)
}

// prepareOverlay writes font, logo and text files for a w x h stream into
// overlay/. ffmpeg runs in that folder and uses relative names (no path
// escaping in filter strings, also on Windows).
func prepareOverlay(w, h int) (overlayParts, string) {
	p := overlayParts{H: h}
	var notes []string
	dir := overlayDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return p, "overlay: " + err.Error()
	}
	if overlayOn() {
		font := ""
		for _, f := range fontCandidates() {
			if fi, err := os.Stat(f); err == nil && fi.Size() > 0 {
				font = f
				break
			}
		}
		if font == "" {
			notes = append(notes, "no font found for the text overlay (install fonts-dejavu or put font.ttf next to config.json)")
		} else if err := copySmallFile(font, filepath.Join(dir, "font.ttf")); err != nil {
			notes = append(notes, "overlay font: "+err.Error())
		} else {
			p.Text = true
			top, bottom := overlayText.get()
			writeOverlayText("top.txt", top)
			writeOverlayText("bottom.txt", bottom)
		}
	}
	if logoOn() {
		if lg := logoImage(); lg != nil {
			b := lg.Bounds()
			lh := h / 9
			r := fitRect(b.Dx(), b.Dy(), lh*4, lh, false)
			img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
			scaleOver(img, img.Bounds(), lg)
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err == nil && os.WriteFile(filepath.Join(dir, "logo.png"), buf.Bytes(), 0644) == nil {
				p.Logo = true
			}
		}
	}
	return p, strings.Join(notes, "; ")
}

// overlayFilter: the drawtext/overlay part of ffmpeg's -vf. in = the scaled
// picture; the result ends in out. Pure (tested).
func overlayFilter(p overlayParts, scale, tail string) string {
	if !p.Text && !p.Logo {
		return scale + tail
	}
	m := p.H / 36
	fs := p.H / 26
	b := p.H / 90
	if b < 4 {
		b = 4
	}
	chain := scale
	if p.Text {
		dt := "drawtext=fontfile=font.ttf:reload=1:expansion=none:fontcolor=white:fontsize=%d:"
		chain += fmt.Sprintf(","+dt+"box=1:boxborderw=%d:textfile=top.txt:boxcolor=0x000000@0.6:x=%d:y=%d", fs, b, m, m)
		// no box below: an empty text must leave no trace
		chain += fmt.Sprintf(","+dt+"borderw=%d:bordercolor=0x000000@0.9:textfile=bottom.txt:x=%d:y=h-th-%d", fs, b/3+1, m, m)
	}
	if !p.Logo {
		return chain + tail
	}
	return "movie=logo.png[lg];[in]" + chain + "[b];[b][lg]overlay=x=W-w-" + fmt.Sprint(m) + ":y=" + fmt.Sprint(m) + tail + "[out]"
}

/* ------------------------- what is on air right now ------------------------ */

type overlayTextState struct {
	sync.Mutex
	top, bottom string
}

var overlayText overlayTextState

func (o *overlayTextState) get() (string, string) {
	o.Lock()
	defer o.Unlock()
	return o.top, o.bottom
}

// writeOverlayText replaces a text file atomically (ffmpeg re-reads it every
// frame). An empty text is a single space: drawtext needs some text.
func writeOverlayText(name, text string) {
	if text == "" {
		text = " "
	}
	p := filepath.Join(overlayDir(), name)
	if b, err := os.ReadFile(p); err == nil && string(b) == text {
		return
	}
	if err := os.WriteFile(p+".tmp", []byte(text), 0644); err == nil {
		_ = os.Rename(p+".tmp", p)
	}
}

// screenTarget decides what is on air. want is the scene the agent asked for
// (live / replay / standby). Pure (tested).
func screenTarget(want string, broadcasting, liveWin, replayWin bool, liveState string) string {
	switch want {
	case "standby":
		return "standby"
	case "replay":
		if replayWin {
			return "replay"
		}
		return "standby"
	}
	if broadcasting && liveWin && (liveState == "active" || liveState == "loading") {
		return "live"
	}
	return "standby"
}

// overlayTexts: the two boxes for what is on air. Pure (tested).
func overlayTexts(target string, broadcasting bool, host, mapName, following string) (top, bottom string) {
	switch target {
	case "live":
		var parts []string
		for _, s := range []string{cleanName(host), mapName} {
			if s = strings.TrimSpace(s); s != "" {
				parts = append(parts, s)
			}
		}
		top = strings.Join(parts, "  |  ")
		if f := strings.TrimSpace(cleanName(following)); f != "" {
			bottom = "Following: " + f
		}
	case "replay":
		top = "REPLAY"
		if f := strings.TrimSpace(cleanName(following)); f != "" {
			bottom = f
		}
	default:
		if broadcasting {
			top = "Switching server ..."
		} else {
			top = "Back soon"
		}
	}
	return top, bottom
}

var screen struct {
	sync.Mutex
	want    string // live | replay | standby (set by setScene without OBS)
	target  string // what is on air
	err     string
	hostFor string // server address the cached hostname belongs to
	host    string
}

// screenWant: setScene without OBS.
func screenWant(name string) {
	logical := name
	switch name {
	case cfg.SceneLive:
		logical = "live"
	case cfg.SceneReplay:
		logical = "replay"
	case cfg.SceneStandby:
		logical = "standby"
	}
	if logical != "live" && logical != "replay" && logical != "standby" {
		return
	}
	screen.Lock()
	screen.want = logical
	screen.Unlock()
}

func screenStatus() map[string]any {
	screen.Lock()
	defer screen.Unlock()
	want := screen.want
	if want == "" {
		want = "live"
	}
	m := map[string]any{"scene": want, "on_air": screen.target}
	if screen.err != "" {
		m["error"] = screen.err
	}
	return m
}

// screenLoop keeps the right picture on air and the overlay texts current.
// X calls never run under st.mu.
var screenKick = make(chan struct{}, 1)

// kickScreen makes the screen loop act now (an angle cut) instead of within 400 ms.
func kickScreen() {
	select {
	case screenKick <- struct{}{}:
	default:
	}
}

func screenLoop() {
	lastErr := ""
	liveWin, replayWin := false, false
	for {
		select {
		case <-screenKick:
		case <-time.After(400 * time.Millisecond):
		}
		if obsOn() || !ffmpegStreamOn() {
			continue
		}
		st.mu.Lock()
		broadcasting := st.desired
		st.mu.Unlock()
		tele := programTele() // the camera angle on air
		prog, pip, nAngles, _ := angleView()
		screen.Lock()
		want := screen.want
		if want == "" {
			want = "live"
		}
		host, hostFor := screen.host, screen.hostFor
		screen.Unlock()
		following := tele.Following
		if rp != nil {
			rp.mu.Lock()
			if want == "replay" {
				following = rp.tele.Following
			}
			rp.mu.Unlock()
		}
		// the player on air: the team next to the name
		if want == "live" && strings.TrimSpace(following) != "" {
			if p := onAirPlayer(liveFollowSlot(tele, "", -1)); p != nil {
				team := p["team"].(string)
				following = cleanName(following) + " (" + strings.ToUpper(team[:1]) + team[1:] + ")" // ASCII: any font
			}
		}
		if tele.Server != "" && tele.Server != hostFor {
			screen.Lock()
			screen.hostFor, screen.host = tele.Server, ""
			screen.Unlock()
			go func(addr string) {
				if info, _, ok := q3GetStatusInfo(addr); ok {
					screen.Lock()
					if screen.hostFor == addr {
						screen.host = info["sv_hostname"]
					}
					screen.Unlock()
				}
			}(tele.Server)
		}
		target := screenTarget(want, broadcasting, liveWin, replayWin, tele.State)
		if !screenSupported {
			target = want
			if want == "live" && !broadcasting {
				target = "standby"
			}
		}
		if screenSupported {
			w, h := streamSize()
			x, y := etWindowOffset(cfg.EtArgs)
			lt := angleTitle(prog)
			var err error
			if nAngles > 1 {
				// every angle on its own place; the one on air on the recorded rectangle
				pos := angleWindowPositions(angleCellsNow(), nAngles, prog, pip)
				at := map[string]image.Point{}
				for k, p := range pos {
					at[angleTitle(k)] = p
				}
				err = screenPlace(os.Getenv("DISPLAY"), at)
				ang.Lock()
				ang.pos = pos
				ang.Unlock()
			} else {
				ang.Lock()
				ang.pos = nil
				ang.Unlock()
			}
			if err == nil {
				liveWin, replayWin, err = screenShow(os.Getenv("DISPLAY"), target, lt, cfg.ReplayTitle, image.Rect(x, y, x+w, y+h))
			}
			e := ""
			if err != nil {
				e = err.Error()
				if e != lastErr {
					log.Printf("screen: %v -- live/replay/standby switching off until it works", err)
				}
			}
			lastErr = e
			screen.Lock()
			screen.err = e
			screen.Unlock()
		}
		top, bottom := overlayTexts(target, broadcasting, host, tele.Map, following)
		if target == "live" && host == "" && tele.Server != "" {
			top = overlayTexts2(tele.Server, tele.Map)
		}
		screen.Lock()
		if screen.target != target {
			log.Printf("screen: on air -> %s", target)
		}
		screen.target = target
		screen.Unlock()
		overlayText.Lock()
		overlayText.top, overlayText.bottom = top, bottom
		overlayText.Unlock()
		if overlayOn() {
			if _, err := os.Stat(overlayDir()); err == nil {
				writeOverlayText("top.txt", top)
				writeOverlayText("bottom.txt", bottom)
			}
		}
	}
}

// overlayTexts2: the top box before the server's name is known.
func overlayTexts2(addr, mapName string) string {
	if mapName == "" {
		return addr
	}
	return addr + "  |  " + mapName
}
