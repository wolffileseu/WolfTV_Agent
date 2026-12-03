package main

/* ------------------------- preview without OBS -----------------------------
 *
 * One ffmpeg grabs a single frame of exactly what the stream ffmpeg grabs
 * (the ET rectangle of the X screen, or the ET window on Windows), with the
 * same overlay (text + logo), scaled to ?width= (default 960) and returned
 * as JPEG. At most one grab at a time; a picture younger than a second is
 * served again instead of grabbing anew (several panel tabs).
 */

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var shot struct {
	sync.Mutex
	at    time.Time
	width int
	jpeg  []byte
}

// previewArgs builds the one-frame command line. Pure (tested).
func previewArgs(o ffOpts, width int) []string {
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if o.Windows {
		a = append(a, "-f", "gdigrab", "-draw_mouse", "0", "-i", "title="+o.Title)
	} else {
		a = append(a, "-f", "x11grab", "-draw_mouse", "0", "-video_size", strconv.Itoa(o.W)+"x"+strconv.Itoa(o.H),
			"-i", x11Input(o.Display, o.X, o.Y))
	}
	scale := "scale=" + strconv.Itoa(o.W) + ":" + strconv.Itoa(o.H)
	return append(a, "-frames:v", "1", "-vf", overlayFilter(o.Overlay, scale, ",scale="+strconv.Itoa(width)+":-2"),
		"-f", "image2pipe", "-c:v", "mjpeg", "-q:v", "4", "pipe:1")
}

func screenPreview(w http.ResponseWriter, r *http.Request) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		writeJSON(w, 409, map[string]string{"error": "no preview on this system without OBS"})
		return
	}
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" {
		writeJSON(w, 409, map[string]string{"error": "no preview: no X display (DISPLAY is empty)"})
		return
	}
	width := 960
	if v, err := strconv.Atoi(r.URL.Query().Get("width")); err == nil && v >= 160 && v <= 1920 {
		width = v
	}
	shot.Lock()
	defer shot.Unlock()
	if time.Since(shot.at) < time.Second && shot.width == width && len(shot.jpeg) > 0 {
		writeJPEG(w, shot.jpeg)
		return
	}
	W, H := streamSize()
	title := argValue(cfg.EtArgs, "cl_wtvTitle")
	if title == "" {
		title = "WolfTV-1"
	}
	ffs.mu.Lock()
	ov, running := ffs.ov, ffs.pid > 0
	ffs.mu.Unlock()
	if !running {
		ov = overlayParts{} // nothing on air: the bare screen
	}
	ox, oy := etWindowOffset(cfg.EtArgs)
	args := previewArgs(ffOpts{Display: os.Getenv("DISPLAY"), X: ox, Y: oy, Title: title, W: W, H: H,
		Windows: runtime.GOOS == "windows", Overlay: ov}, width)
	path := cfg.FFmpegPath
	if path == "" {
		path = "ffmpeg"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, path, args...)
	// the folder exists once a stream ran; a camera that never streamed has none yet
	_ = os.MkdirAll(overlayDir(), 0755)
	c.Dir = overlayDir()
	hideWindow(c)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil || out.Len() == 0 {
		msg := errb.String()
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		if err == nil {
			msg = "ffmpeg returned no picture"
		} else if msg == "" {
			msg = err.Error()
		}
		writeJSON(w, 502, map[string]string{"error": "preview failed: " + msg})
		return
	}
	shot.at, shot.width, shot.jpeg = time.Now(), width, out.Bytes()
	writeJPEG(w, shot.jpeg)
}

func writeJPEG(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = w.Write(b)
}

// anglePreview grabs one frame of a camera angle that is not on air: its
// window sits on its own place of the X screen (angles.go). One at a time.
func anglePreview(w http.ResponseWriter, r *http.Request, k int) {
	ang.Lock()
	p, ok := ang.pos[k]
	ang.Unlock()
	if !ok || runtime.GOOS != "linux" {
		writeJSON(w, 409, map[string]string{"error": fmt.Sprintf("angle %d has no place on the screen (not running?)", k)})
		return
	}
	width := 480
	if v, err := strconv.Atoi(r.URL.Query().Get("width")); err == nil && v >= 160 && v <= 1920 {
		width = v
	}
	W, H := streamSize()
	args := previewArgs(ffOpts{Display: os.Getenv("DISPLAY"), X: p.X, Y: p.Y, W: W, H: H}, width)
	path := cfg.FFmpegPath
	if path == "" {
		path = "ffmpeg"
	}
	anglePrevMu.Lock()
	defer anglePrevMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, path, args...)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil || out.Len() == 0 {
		msg := errb.String()
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		writeJSON(w, 502, map[string]string{"error": "angle preview failed: " + strings.TrimSpace(msg)})
		return
	}
	writeJPEG(w, out.Bytes())
}

var anglePrevMu sync.Mutex
