package main

/* ------------------- stream quality, set from the panel --------------------
 *
 * One place for "how does the stream look": resolution (480p..2160p), fps,
 * bitrate, encoder (auto | x264 | nvenc | vaapi | qsv | amf), x264 preset and
 * GPU rendering of ET. config.json holds the defaults; the panel overrides
 * them in stream.json next to it (GET/POST /stream/config), live:
 *
 *   resolution   ET gets r_custom* + vid_restart over the pipe; ffmpeg restarts
 *                with the new size; OBS gets the new canvas/output size.
 *   fps/bitrate/encoder/preset   ffmpeg restarts (a few seconds of stream gap).
 *   gpu_render   needs a new ET (Linux, VirtualGL) -- reported, not forced.
 *
 * "auto" picks what this machine can really do: hw.go tests every encoder
 * once, GPU or not, Windows or Linux.
 */

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/andreykaipov/goobs/api/requests/config"
)

// StreamSettings is stream.json; empty / zero = config.json's value.
type StreamSettings struct {
	Resolution  string `json:"resolution,omitempty"`
	FPS         int    `json:"fps,omitempty"`
	BitrateKbps int    `json:"bitrate_kbps,omitempty"`
	Encoder     string `json:"encoder,omitempty"`
	Preset      string `json:"preset,omitempty"`
	GPURender   string `json:"gpu_render,omitempty"`
	// without OBS: text overlay (server, map, player) and logo, on|off (default on)
	Overlay string `json:"overlay,omitempty"`
	Logo    string `json:"logo,omitempty"`
}

var (
	streamEncoders = []string{"auto", "x264", "nvenc", "vaapi", "qsv", "amf"}
	x264Presets    = []string{"ultrafast", "superfast", "veryfast", "faster", "fast", "medium"}
	gpuRenderModes = []string{"auto", "on", "off"}
)

var sset struct {
	sync.Mutex
	cur StreamSettings
}

func streamSettingsFile() string { return filepath.Join(filepath.Dir(configPath), "stream.json") }

func oneOf(v string, list []string) bool {
	for _, x := range list {
		if v == x {
			return true
		}
	}
	return false
}

// validStreamSettings normalises s and reports the first bad value.
func validStreamSettings(s *StreamSettings) error {
	s.Resolution = strings.ToLower(strings.TrimSpace(s.Resolution))
	s.Encoder = strings.ToLower(strings.TrimSpace(s.Encoder))
	s.Preset = strings.ToLower(strings.TrimSpace(s.Preset))
	s.GPURender = strings.ToLower(strings.TrimSpace(s.GPURender))
	s.Overlay = strings.ToLower(strings.TrimSpace(s.Overlay))
	s.Logo = strings.ToLower(strings.TrimSpace(s.Logo))
	for _, v := range []string{s.Overlay, s.Logo} {
		if v != "" && v != "on" && v != "off" {
			return fmt.Errorf("overlay / logo: on or off")
		}
	}
	switch {
	case s.Resolution != "" && !oneOf(s.Resolution, resolutionOrder):
		return fmt.Errorf("resolution: one of %s", strings.Join(resolutionOrder, ", "))
	case s.FPS != 0 && (s.FPS < 10 || s.FPS > 60):
		return fmt.Errorf("fps: 10..60")
	case s.BitrateKbps != 0 && (s.BitrateKbps < 300 || s.BitrateKbps > 50000):
		return fmt.Errorf("bitrate_kbps: 300..50000")
	case s.Encoder != "" && !oneOf(s.Encoder, streamEncoders):
		return fmt.Errorf("encoder: one of %s", strings.Join(streamEncoders, ", "))
	case s.Preset != "" && !oneOf(s.Preset, x264Presets):
		return fmt.Errorf("preset: one of %s", strings.Join(x264Presets, ", "))
	case s.GPURender != "" && !oneOf(s.GPURender, gpuRenderModes):
		return fmt.Errorf("gpu_render: auto, on or off")
	}
	return nil
}

// loadStreamSettings reads stream.json (once at startup).
func loadStreamSettings() {
	var s StreamSettings
	if b, err := os.ReadFile(streamSettingsFile()); err == nil {
		if err := json.Unmarshal(b, &s); err != nil || validStreamSettings(&s) != nil {
			log.Printf("stream: %s is invalid -- using config.json's stream settings", streamSettingsFile())
			s = StreamSettings{}
		}
	}
	sset.Lock()
	sset.cur = s
	sset.Unlock()
}

// applyStreamOverlay puts stream.json and the defaults over a config read
// from config.json. Used at startup and on /reload (so a reload does not see
// the panel's values as "changed in config.json").
func applyStreamOverlay(c *Config) {
	sset.Lock()
	s := sset.cur
	sset.Unlock()
	if s.Resolution != "" {
		c.Resolution = s.Resolution
	}
	if s.FPS > 0 {
		c.StreamFPS = s.FPS
	}
	if s.BitrateKbps > 0 {
		c.StreamBitrateKbps = s.BitrateKbps
	}
	if s.Encoder != "" {
		c.StreamEncoder = s.Encoder
	}
	if s.Preset != "" {
		c.StreamPreset = s.Preset
	}
	if s.GPURender != "" {
		c.GPURender = s.GPURender
	}
	if c.StreamFPS <= 0 {
		c.StreamFPS = 30
	}
	if c.StreamBitrateKbps <= 0 {
		c.StreamBitrateKbps = 3500
	}
	if c.StreamPreset == "" {
		c.StreamPreset = "veryfast"
	}
	if c.StreamEncoder == "" {
		c.StreamEncoder = "auto"
	}
	if c.GPURender == "" {
		c.GPURender = "auto"
	}
	applyStreamTarget(c) // the panel's stream target over stream_url
}

// pickEncoder resolves "auto" (and an encoder this box cannot use) against
// the detected hardware. Pure (tested).
func pickEncoder(want string, usable []string) (enc string, note string) {
	has := func(e string) bool { return oneOf(e, usable) }
	if want != "" && want != "auto" {
		if has(want) {
			return want, ""
		}
		note = want + " is not usable on this machine -- x264 (CPU) instead"
		want = "auto"
	}
	for _, e := range []string{"nvenc", "vaapi", "qsv", "amf"} {
		if has(e) {
			return e, note
		}
	}
	return "x264", note
}

// currentEncoder is the encoder the next ffmpeg uses (+ render node for VAAPI).
func currentEncoder() (enc, render, note string) {
	h := detectHW(false)
	enc, note = pickEncoder(cfg.StreamEncoder, h.Encoders)
	if enc == "vaapi" {
		if g := h.firstOf("intel", "amd"); g != nil {
			render = g.Render
		}
	}
	return enc, render, note
}

// gpuRenderPrefix is the command ET is started through for GPU rendering on
// a headless Linux box: vglrun on the first real GPU (EGL, no X server on the
// GPU needed). nil = plain software/desktop OpenGL. Cheap (sysfs, PATH).
func gpuRenderPrefix() (prefix []string, why string) {
	if runtime.GOOS != "linux" {
		return nil, "the desktop's OpenGL driver renders ET"
	}
	mode := cfg.GPURender
	if mode == "off" {
		return nil, "off"
	}
	vgl, _ := exec.LookPath("vglrun")
	var gpu *gpuInfo
	h := &hwInfo{GPUs: listGPUs()}
	gpu = h.realGPU()
	switch {
	case gpu == nil:
		return nil, "no GPU found -- software OpenGL (Mesa llvmpipe)"
	case vgl == "":
		return nil, "GPU " + gpu.Name + " found, but VirtualGL (vglrun) is not installed -- run `wolftv-agent setup` again"
	}
	dev := gpu.Card
	if dev == "" {
		dev = "egl"
	}
	return []string{vgl, "-d", dev}, "VirtualGL on " + gpu.Name + " (" + dev + ")"
}

// etCommand builds the ET exec.Cmd, through vglrun when GPU rendering is on.
// vglrun execs ET, so the PID is ET's own.
func etCommand(args []string) *exec.Cmd {
	var c *exec.Cmd
	if p, _ := gpuRenderPrefix(); len(p) > 0 {
		c = exec.Command(p[0], append(append(p[1:], cfg.EtPath), args...)...)
	} else {
		c = exec.Command(cfg.EtPath, args...)
	}
	if t := pipeToken(); t != "" {
		c.Env = append(os.Environ(), "WOLFTV_PIPE_TOKEN="+t) // client 1.6+: only the agent may drive it
	}
	return c
}

// xvfbScreen returns the screen size of the Xvfb serving $DISPLAY (from its
// command line), 0,0 when unknown (a real X server, Windows).
func xvfbScreen(display string) (int, int) {
	if runtime.GOOS != "linux" || display == "" {
		return 0, 0
	}
	procs, _ := os.ReadDir("/proc")
	for _, p := range procs {
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + p.Name() + "/cmdline")
		if err != nil {
			continue
		}
		a := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		if len(a) < 2 || !strings.Contains(filepath.Base(a[0]), "Xvfb") || a[1] != display {
			continue
		}
		for i := 0; i+2 < len(a); i++ {
			if a[i] == "-screen" {
				var w, h int
				if n, _ := fmt.Sscanf(a[i+2], "%dx%d", &w, &h); n == 2 {
					return w, h
				}
			}
		}
	}
	return 0, 0
}

func streamMode() string {
	switch {
	case obsOn():
		return "obs"
	case ffmpegStreamOn():
		return "ffmpeg"
	}
	return "none"
}

func streamConfigView() map[string]any {
	sset.Lock()
	s := sset.cur
	sset.Unlock()
	w, h := streamSize()
	m := map[string]any{
		"settings":    s,
		"mode":        streamMode(),
		"resolutions": resolutionOrder,
		"encoders":    streamEncoders,
		"presets":     x264Presets,
		"effective": map[string]any{
			"resolution": cfg.Resolution, "width": w, "height": h, "fps": cfg.StreamFPS,
			"bitrate_kbps": cfg.StreamBitrateKbps, "encoder": cfg.StreamEncoder,
			"preset": cfg.StreamPreset, "gpu_render": cfg.GPURender,
		},
	}
	if sw, sh := xvfbScreen(os.Getenv("DISPLAY")); sw > 0 {
		m["screen"] = fmt.Sprintf("%dx%d", sw, sh)
	}
	_, why := gpuRenderPrefix()
	m["render"] = why
	if !obsOn() {
		m["screen_control"] = screenStatus()
	}
	hwCache.Lock()
	h0 := hwCache.info
	hwCache.Unlock()
	if h0 != nil {
		enc, _, note := currentEncoder()
		m["hw"] = h0
		m["encoder_used"] = enc
		if note != "" {
			m["encoder_note"] = note
		}
	}
	return m
}

// updateStreamSettings merges a patch, persists stream.json and applies what
// can be applied live. Returns notes for the panel.
func updateStreamSettings(patch []byte) (notes []string, err error) {
	sset.Lock()
	next := sset.cur
	if err := json.Unmarshal(patch, &next); err != nil {
		sset.Unlock()
		return nil, fmt.Errorf("invalid JSON: %v", err)
	}
	if err := validStreamSettings(&next); err != nil {
		sset.Unlock()
		return nil, err
	}
	if next.Resolution != "" {
		wh := resolutionPresets[next.Resolution]
		if sw, sh := xvfbScreen(os.Getenv("DISPLAY")); sw > 0 && (wh[0] > sw || wh[1] > sh) {
			sset.Unlock()
			return nil, fmt.Errorf("%s does not fit the virtual screen (%dx%d) -- run `wolftv-agent setup` again (new setups get a 4K screen)", next.Resolution, sw, sh)
		}
	}
	prev := sset.cur
	sset.cur = next
	sset.Unlock()
	pictureChanged := prev.Overlay != next.Overlay || prev.Logo != next.Logo
	b, _ := json.MarshalIndent(next, "", "  ")
	if err := os.WriteFile(streamSettingsFile()+".tmp", append(b, '\n'), 0644); err == nil {
		_ = os.Rename(streamSettingsFile()+".tmp", streamSettingsFile())
	} else {
		log.Printf("stream: could not persist stream.json: %v", err)
	}

	cfgMu.Lock()
	old := cfg
	applyStreamOverlay(&cfg)
	now := cfg
	cfgMu.Unlock()

	resChanged := old.Resolution != now.Resolution
	if resChanged {
		notes = append(notes, applyLiveResolution()...)
	}
	if obsOn() {
		if resChanged || old.StreamFPS != now.StreamFPS {
			notes = append(notes, applyOBSVideo())
		}
		if old.StreamBitrateKbps != now.StreamBitrateKbps || old.StreamEncoder != now.StreamEncoder {
			notes = append(notes, "bitrate and encoder are set in OBS itself (Settings -> Output) when OBS streams")
		}
	} else if ffmpegStreamOn() && (resChanged || pictureChanged || old.StreamFPS != now.StreamFPS || old.StreamBitrateKbps != now.StreamBitrateKbps ||
		old.StreamEncoder != now.StreamEncoder || old.StreamPreset != now.StreamPreset) {
		if ffmpegRestart() {
			notes = append(notes, "stream restarted with the new settings (a few seconds gap)")
		}
	}
	if old.GPURender != now.GPURender {
		_, why := gpuRenderPrefix()
		notes = append(notes, "GPU rendering: "+why+" -- takes effect when ET starts next (Rotate / Watch)")
	}
	log.Printf("stream: settings via panel: %s %d fps %d kbit/s, encoder %s, preset %s, gpu render %s",
		now.Resolution, now.StreamFPS, now.StreamBitrateKbps, now.StreamEncoder, now.StreamPreset, now.GPURender)
	return notes, nil
}

// applyLiveResolution switches the running live ET to the new size.
func applyLiveResolution() []string {
	w, h := streamSize()
	st.mu.Lock()
	up := st.pipeUp
	if up {
		for _, l := range []string{"r_mode -1", fmt.Sprintf("r_customwidth %d", w), fmt.Sprintf("r_customheight %d", h), "vid_restart"} {
			st.pipeExecLocked(l)
		}
	}
	st.mu.Unlock()
	if up {
		return []string{fmt.Sprintf("ET switched to %dx%d (vid_restart)", w, h)}
	}
	return []string{fmt.Sprintf("ET starts with %dx%d next time", w, h)}
}

// applyOBSVideo sets OBS's canvas and output size and fps.
func applyOBSVideo() string {
	c, err := obsClient()
	if err != nil {
		return "OBS video size not changed: " + err.Error()
	}
	w, h := streamSize()
	fw, fh, fps, one := float64(w), float64(h), float64(cfg.StreamFPS), 1.0
	_, err = c.Config.SetVideoSettings(&config.SetVideoSettingsParams{
		BaseWidth: &fw, BaseHeight: &fh, OutputWidth: &fw, OutputHeight: &fh,
		FpsNumerator: &fps, FpsDenominator: &one,
	})
	if err != nil {
		return "OBS refused the video size (stop the stream in OBS first): " + err.Error()
	}
	return fmt.Sprintf("OBS canvas/output set to %dx%d at %d fps", w, h, cfg.StreamFPS)
}

// GET  /stream/config -> settings, effective values, hardware (when detected)
// POST /stream/config -> partial StreamSettings JSON
func handleStreamConfig(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, streamConfigView())
	case http.MethodPost:
		body, err := readLimited(r, 16*1024)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		notes, err := updateStreamSettings(body)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		v := streamConfigView()
		v["notes"] = notes
		writeJSON(w, 200, v)
	default:
		writeJSON(w, 405, map[string]string{"error": "GET or POST"})
	}
}

// GET /stream/hw[?refresh=1] -> GPUs and usable encoders (tests take seconds)
func handleStreamHW(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	h := detectHW(r.URL.Query().Get("refresh") == "1")
	enc, _, note := currentEncoder()
	_, why := gpuRenderPrefix()
	writeJSON(w, 200, map[string]any{"hw": h, "encoder_used": enc, "encoder_note": note, "render": why})
}
