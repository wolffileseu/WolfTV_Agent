package main

/* ---------------------- ffmpeg streaming (no OBS) --------------------------
 *
 * On a headless Linux server OBS is too heavy (it composites on the CPU as
 * well). With obs_enabled false and stream_url set, the agent streams the ET
 * screen itself: ffmpeg grabs the X display ET draws into (Xvfb; on Windows
 * the ET window by its title, gdigrab), encodes it (x264 on the CPU, or
 * NVENC / VAAPI / QuickSync / AMF on a GPU -- see stream_settings.go) and
 * pushes FLV/RTMP(S) to the target (stream_url, or the panel's
 * stream-target.json). Overlay and screen switching: overlay.go; the sound
 * is the game's own (stream_audio.go), its level is measured from ffmpeg's
 * log (stream_meter.go).
 *
 * Like ET, ffmpeg survives an agent restart / update: the new agent finds the
 * running ffmpeg by its command line (same stream URL) and adopts it instead
 * of starting a second stream.
 */

import (
	"fmt"
	"image"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ffStreamState struct {
	mu       sync.Mutex
	want     bool
	cmd      *exec.Cmd
	pid      int // running ffmpeg: ours (cmd) or adopted
	since    time.Time
	lastErr  string
	restarts int
	kick     chan struct{}
	ov       overlayParts // overlay of the running ffmpeg (for /preview)
	// picture in picture (camera angles): the running ffmpeg has the second
	// input and takes filter commands on stdin
	pip      *pipOpts
	stdin    io.WriteCloser
	pipShown int // x the pip overlay was last set to (-1 = unknown)
}

// pipOpts: the second grabbed rectangle (where the picture-in-picture angle
// window sits) and where it is drawn, small, into the picture.
type pipOpts struct {
	X, Y   int // grab position on the X screen
	PW, PH int // drawn size
	PX, PY int // drawn position when shown
}

const pipHiddenX = 100000 // overlay x outside the picture = not drawn

// pipLayout computes the picture-in-picture geometry. Pure (tested).
func pipLayout(cell image.Point, w, h, sizePct int, corner string) *pipOpts {
	pw := w * sizePct / 100 &^ 1
	ph := pw * h / w &^ 1
	m := h / 36
	p := &pipOpts{X: cell.X, Y: cell.Y, PW: pw, PH: ph, PX: w - pw - m, PY: h - ph - m}
	if corner == "bl" || corner == "tl" {
		p.PX = m
	}
	if corner == "tr" || corner == "tl" {
		p.PY = m + h/12 // below the top text box / the logo
	}
	return p
}

var ffs = &ffStreamState{kick: make(chan struct{}, 1)}

// ffmpegStreamOn: the agent streams with ffmpeg (no OBS, stream_url set).
func ffmpegStreamOn() bool {
	return !obsOn() && cfg.StreamURL != "" && (runtime.GOOS == "linux" || runtime.GOOS == "windows")
}

// maskStreamURL hides the stream key for logs and /status.
func maskStreamURL(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return "(stream url)"
	}
	path := p.Path
	if i := strings.LastIndexByte(path, '/'); i >= 0 && i < len(path)-1 {
		path = path[:i+1] + "****"
	}
	return p.Scheme + "://" + p.Host + path
}

func streamSize() (int, int) {
	if wh, ok := resolutionPresets[strings.ToLower(strings.TrimSpace(cfg.Resolution))]; ok {
		return wh[0], wh[1]
	}
	return 1280, 720
}

// x11Input turns $DISPLAY into ffmpeg's x11grab input ("host:N.S+X,Y").
func x11Input(display string, x, y int) string {
	if display == "" {
		display = ":0"
	}
	if i := strings.LastIndexByte(display, ':'); i >= 0 && !strings.Contains(display[i:], ".") {
		display += ".0"
	}
	return fmt.Sprintf("%s+%d,%d", display, x, y)
}

// etWindowOffset is where ET's window sits on the X screen: from
// r_windowLocation "display,x,y" in et_args (setup uses 0,1,1), else 0,0.
func etWindowOffset(args []string) (int, int) {
	var d, x, y int
	if n, _ := fmt.Sscanf(argValue(args, "r_windowLocation"), "%d,%d,%d", &d, &x, &y); n == 3 && x >= 0 && y >= 0 {
		return x, y
	}
	return 0, 0
}

// ffOpts is everything one ffmpeg command line depends on.
type ffOpts struct {
	Display string // X display (Linux)
	X, Y    int    // ET window position on it
	Title   string // ET window title (Windows gdigrab)
	URL     string
	W, H    int
	FPS     int
	Kbps    int
	Preset  string // x264 preset
	Encoder string // x264 | nvenc | vaapi | qsv | amf
	Render  string // VAAPI render node
	Windows bool
	Audio   []string // ffmpeg input args for the sound; nil = silence
	Overlay overlayParts
	Pip     *pipOpts // second input for picture in picture (Linux), nil = none
}

// ffmpegArgs builds the command line. Pure (tested).
func ffmpegArgs(o ffOpts) []string {
	size := fmt.Sprintf("%dx%d", o.W, o.H)
	// level+info: the sound meter's lines are info; the log reader keeps only
	// warnings/errors otherwise (stream_meter.go)
	pip := o.Pip
	if o.Windows {
		pip = nil
	}
	a := []string{"-hide_banner", "-loglevel", "level+info", "-nostats"}
	if pip == nil {
		a = append(a, "-nostdin") // with pip the agent sends filter commands on stdin
	}
	if o.Encoder == "vaapi" {
		a = append(a, "-vaapi_device", o.Render)
	}
	a = append(a, "-thread_queue_size", "512")
	if o.Windows {
		a = append(a, "-f", "gdigrab", "-draw_mouse", "0", "-framerate", strconv.Itoa(o.FPS), "-i", "title="+o.Title)
	} else {
		a = append(a, "-f", "x11grab", "-draw_mouse", "0", "-framerate", strconv.Itoa(o.FPS),
			"-video_size", size, "-i", x11Input(o.Display, o.X, o.Y))
		if pip != nil {
			a = append(a, "-thread_queue_size", "512", "-f", "x11grab", "-draw_mouse", "0", "-framerate", strconv.Itoa(o.FPS),
				"-video_size", size, "-i", x11Input(o.Display, pip.X, pip.Y))
		}
	}
	audio := o.Audio
	meter := len(audio) > 0 // measure real sound only, not the silent track
	if len(audio) == 0 {
		audio = []string{"-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=48000"}
	}
	a = append(a, audio...)
	audioIdx := "1:a"
	if pip != nil {
		audioIdx = "2:a"
	}
	// vf: the picture chain; with pip it becomes a filter graph with the
	// second input drawn small (hidden until the agent moves it in)
	vf := func(chain string) []string {
		if pip == nil {
			return []string{"-map", "0:v", "-map", audioIdx, "-vf", chain}
		}
		// the small picture with a thin light frame
		pre := fmt.Sprintf("[1:v]scale=%d:%d,setsar=1,pad=%d:%d:2:2:color=white@0.85[pp];[0:v][pp]overlay@pip=x=%d:y=%d:eof_action=pass[m];",
			pip.PW-4, pip.PH-4, pip.PW, pip.PH, pipHiddenX, pip.PY)
		if strings.Contains(chain, "[in]") {
			chain = strings.Replace(strings.Replace(chain, "[in]", "[m]", 1), "[out]", "[vout]", 1)
		} else {
			chain = "[m]" + chain + "[vout]"
		}
		return []string{"-filter_complex", pre + chain, "-map", "[vout]", "-map", audioIdx}
	}
	// the window grab may be a few pixels off (borders): always scale to the
	// exact stream size
	scale := "scale=" + strconv.Itoa(o.W) + ":" + strconv.Itoa(o.H)
	kb := strconv.Itoa(o.Kbps) + "k"
	switch o.Encoder {
	case "nvenc":
		a = append(append(a, vf(overlayFilter(o.Overlay, scale, ",format=yuv420p"))...), "-c:v", "h264_nvenc", "-preset", "p4", "-tune", "ll", "-rc", "cbr")
	case "vaapi":
		a = append(append(a, vf(overlayFilter(o.Overlay, scale, ",format=nv12,hwupload"))...), "-c:v", "h264_vaapi", "-rc_mode", "CBR")
	case "qsv":
		a = append(append(a, vf(overlayFilter(o.Overlay, scale, ",format=nv12"))...), "-c:v", "h264_qsv", "-preset", "veryfast")
	case "amf":
		a = append(append(a, vf(overlayFilter(o.Overlay, scale, ",format=yuv420p"))...), "-c:v", "h264_amf", "-usage", "lowlatency", "-rc", "cbr")
	default:
		a = append(append(a, vf(overlayFilter(o.Overlay, scale, ""))...), "-c:v", "libx264", "-preset", o.Preset, "-pix_fmt", "yuv420p")
	}
	a = append(a, "-b:v", kb, "-maxrate", kb, "-bufsize", strconv.Itoa(2*o.Kbps)+"k",
		"-g", strconv.Itoa(2*o.FPS), "-keyint_min", strconv.Itoa(2*o.FPS))
	if o.Encoder == "" || o.Encoder == "x264" {
		a = append(a, "-sc_threshold", "0")
	}
	// aresample=async keeps the sound in step with the grabbed picture
	af := "aresample=async=1000"
	if meter {
		af += meterFilter
	}
	return append(a, "-af", af, "-c:a", "aac", "-b:a", "160k", "-ar", "48000", "-ac", "2", "-f", "flv", o.URL)
}

// findRunningFFmpeg returns the PID of an ffmpeg already pushing to our
// stream URL (left by a previous agent), 0 if none.
func findRunningFFmpeg(streamURL string) int {
	for _, p := range processCmdlines("ffmpeg") {
		for _, a := range p.args[1:] {
			if a == streamURL || strings.Contains(a, streamURL) {
				return p.pid
			}
		}
	}
	return 0
}

// isOurGrab: an ffmpeg command line that records our screen / ET window.
// Pure (tested).
func isOurGrab(args []string, display, title string, windows bool) bool {
	cl := strings.Join(args, " ")
	if windows {
		return strings.Contains(cl, "gdigrab") && strings.Contains(cl, "title="+title)
	}
	screen := strings.SplitN(x11Input(display, 0, 0), "+", 2)[0] + "+"
	if !strings.Contains(cl, "x11grab") {
		return false
	}
	for _, a := range args {
		if strings.HasPrefix(a, screen) {
			return true
		}
	}
	return false
}

// killStrayFFmpeg ends ffmpegs that record our screen but stream somewhere
// else (an old stream_url after the key was changed): one camera, one stream.
func killStrayFFmpeg(display, title string) {
	win := runtime.GOOS == "windows"
	for _, p := range processCmdlines("ffmpeg") {
		if isOurGrab(p.args, display, title, win) {
			killPID(p.pid, "ffmpeg", "it records this camera but streams to another URL (stream key changed?)")
		}
	}
}

// tailBuffer keeps the last n bytes written to it (ffmpeg's stderr).
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	n   int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.n {
		t.buf = t.buf[len(t.buf)-t.n:]
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

func ffmpegStreamStart() {
	if !ffmpegStreamOn() {
		return
	}
	ffs.mu.Lock()
	ffs.want = true
	ffs.mu.Unlock()
	select {
	case ffs.kick <- struct{}{}:
	default:
	}
}

// ffmpegStreamStop ends the stream (ffmpeg gets SIGINT for a clean FLV end,
// then SIGKILL after 3 s).
func ffmpegStreamStop() {
	ffs.mu.Lock()
	ffs.want = false
	pid := ffs.pid
	ffs.mu.Unlock()
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Signal(os.Interrupt)
		for i := 0; i < 12 && pidAlive(pid); i++ {
			time.Sleep(250 * time.Millisecond)
		}
		if pidAlive(pid) {
			_ = p.Kill()
		}
	}
	log.Println("stream: ffmpeg stopped")
}

// ffmpegRestart stops the running ffmpeg; the loop starts a new one with the
// current settings. false = nothing was streaming.
func ffmpegRestart() bool {
	ffs.mu.Lock()
	want, pid := ffs.want, ffs.pid
	ffs.mu.Unlock()
	if !want || pid <= 0 {
		return false
	}
	ffmpegStreamStop()
	ffmpegStreamStart()
	return true
}

func ffmpegStreaming() bool {
	ffs.mu.Lock()
	defer ffs.mu.Unlock()
	return ffs.pid > 0 && pidAlive(ffs.pid)
}

func ffmpegStatus() map[string]any {
	ffs.mu.Lock()
	defer ffs.mu.Unlock()
	m := map[string]any{"mode": "ffmpeg", "target": maskStreamURL(cfg.StreamURL), "wanted": ffs.want, "audio": streamAudioDesc(),
		"running": ffs.pid > 0 && pidAlive(ffs.pid), "restarts": ffs.restarts}
	if !ffs.since.IsZero() && ffs.pid > 0 {
		m["uptime_sec"] = int(time.Since(ffs.since).Seconds())
	}
	if ffs.lastErr != "" {
		m["last_error"] = ffs.lastErr
	}
	fflog.Lock()
	m["meter"] = !fflog.meterAt.IsZero() && time.Since(fflog.meterAt) < meterStale
	fflog.Unlock()
	return m
}

// ffmpegLoop keeps ffmpeg running while the stream is wanted.
func ffmpegLoop() {
	backoff := 3 * time.Second
	for {
		hb.beat("ffmpeg")
		select {
		case <-ffs.kick:
		case <-time.After(2 * time.Second):
		}
		ffs.mu.Lock()
		want, pid, cmd := ffs.want, ffs.pid, ffs.cmd
		ffs.mu.Unlock()
		if !want || (pid > 0 && (cmd != nil || pidAlive(pid))) {
			if want && pid > 0 {
				backoff = 3 * time.Second
			}
			continue
		}
		if pid > 0 { // adopted ffmpeg died
			ffs.mu.Lock()
			ffs.pid = 0
			ffs.mu.Unlock()
		}
		if old := findRunningFFmpeg(cfg.StreamURL); old > 0 {
			ffs.mu.Lock()
			ffs.pid, ffs.since, ffs.cmd = old, time.Now(), nil
			ffs.mu.Unlock()
			log.Printf("stream: ffmpeg from a previous agent is still streaming (pid %d) -- adopted, no second stream", old)
			continue
		}
		path := cfg.FFmpegPath
		if path == "" {
			path = "ffmpeg"
		}
		w, h := streamSize()
		enc, render, note := currentEncoder()
		if note != "" {
			log.Println("stream:", note)
		}
		title := argValue(cfg.EtArgs, "cl_wtvTitle")
		if title == "" {
			title = "WolfTV-1"
		}
		killStrayFFmpeg(os.Getenv("DISPLAY"), title)
		setupStreamAudio()
		audioIn, audioEnv := ffmpegAudioInput()
		ox, oy := etWindowOffset(cfg.EtArgs)
		ov, ovNote := prepareOverlay(w, h)
		if ovNote != "" {
			log.Println("stream:", ovNote)
		}
		pip := streamPipOpts(w, h)
		args := ffmpegArgs(ffOpts{Display: os.Getenv("DISPLAY"), X: ox, Y: oy, Title: title, URL: cfg.StreamURL, W: w, H: h,
			FPS: cfg.StreamFPS, Kbps: cfg.StreamBitrateKbps, Preset: cfg.StreamPreset, Encoder: enc, Render: render,
			Windows: runtime.GOOS == "windows", Audio: audioIn, Overlay: ov, Pip: pip})
		c := exec.Command(path, args...)
		var stdin io.WriteCloser
		if pip != nil {
			stdin, _ = c.StdinPipe()
		}
		c.Dir = overlayDir() // overlay files by relative name
		if len(audioEnv) > 0 {
			c.Env = append(os.Environ(), audioEnv...)
		}
		hideWindow(c)
		logf, lerr := openFFLog()
		if lerr != nil {
			log.Println("stream: ffmpeg log:", lerr)
		} else {
			c.Stderr = logf // a file: ffmpeg must not die with the agent's pipe
		}
		err := c.Start()
		if logf != nil {
			logf.Close() // ffmpeg has its own handle
		}
		if err != nil {
			ffs.mu.Lock()
			ffs.lastErr = "ffmpeg did not start: " + err.Error()
			ffs.mu.Unlock()
			log.Println("stream:", "ffmpeg did not start:", err)
			time.Sleep(backoff)
			continue
		}
		ffs.mu.Lock()
		ffs.cmd, ffs.pid, ffs.since, ffs.ov = c, c.Process.Pid, time.Now(), ov
		ffs.pip, ffs.stdin, ffs.pipShown = pip, stdin, -1
		ffs.mu.Unlock()
		if pip != nil {
			goGuarded("ffmpeg-pip", func() { time.Sleep(2 * time.Second); pipApply() })
		}
		log.Printf("stream: ffmpeg pid %d -> %s (%dx%d %d fps %d kbit/s, encoder %s, display %s)",
			c.Process.Pid, maskStreamURL(cfg.StreamURL), w, h, cfg.StreamFPS, cfg.StreamBitrateKbps, enc, os.Getenv("DISPLAY"))
		goGuarded("ffmpeg-wait", func() {
			err := c.Wait()
			ffLogPoll()
			msg := ffLastError()
			msg = strings.ReplaceAll(msg, cfg.StreamURL, maskStreamURL(cfg.StreamURL))
			ffs.mu.Lock()
			if ffs.cmd == c {
				ffs.cmd, ffs.pid = nil, 0
				ffs.pip, ffs.stdin = nil, nil
			}
			want := ffs.want
			if want {
				ffs.restarts++
				ffs.lastErr = fmt.Sprintf("ffmpeg exited (%v): %s", err, msg)
			}
			ffs.mu.Unlock()
			if want {
				log.Printf("stream: ffmpeg exited (%v): %s -- restarting", err, msg)
			}
		})
		time.Sleep(backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

var ffLoopsOnce sync.Once

// ensureFFmpegLoops starts the stream and screen loops once (at startup, or
// when the panel sets a stream target later). false = ffmpeg cannot stream here.
func ensureFFmpegLoops() bool {
	if !ffmpegStreamOn() {
		return false
	}
	ffLoopsOnce.Do(func() {
		setupStreamAudio()
		goGuarded("ffmpeg-stream", ffmpegLoop)
		goGuarded("ffmpeg-log", ffLogLoop)
		goGuarded("screen", screenLoop)
	})
	return true
}

// setupFFmpegStream starts the stream loop; after an agent restart with a
// running broadcast the stream is wanted again (and an old ffmpeg adopted).
func setupFFmpegStream() {
	if !ffmpegStreamOn() {
		if !obsOn() && cfg.StreamURL == "" {
			log.Println("stream: no OBS and no stream_url -- ET only, nothing is streamed")
		}
		return
	}
	ensureFFmpegLoops()
	st.mu.Lock()
	desired := st.desired
	st.mu.Unlock()
	if desired {
		ffmpegStreamStart()
	}
}

// streamPipOpts: the picture-in-picture input for the next ffmpeg, when the
// camera angles allow it (agent's own stream on X, pip switched on).
func streamPipOpts(w, h int) *pipOpts {
	if runtime.GOOS != "linux" || !screenSupported || obsOn() {
		return nil
	}
	c := anglesCfg()
	if !c.Pip || anglesCount() < 2 {
		return nil
	}
	cells := angleCellsNow()
	if len(cells) < 2 {
		return nil
	}
	return pipLayout(cells[1], w, h, c.PipSize, c.PipCorner)
}

// pipApply shows or hides the picture in picture in the running ffmpeg (a
// filter command on its stdin -- no restart, no gap in the stream).
func pipApply() {
	if obsOn() {
		obsPipKick() // OBS: the pip is a scene item (obs_pip.go)
		return
	}
	_, pip, _, _ := angleView()
	ffs.mu.Lock()
	defer ffs.mu.Unlock()
	if ffs.pip == nil || ffs.stdin == nil {
		if pip > 0 && ffs.pid > 0 && ffs.pip == nil {
			log.Println("angles: picture in picture needs an ffmpeg started with it -- restarting the stream")
			go ffmpegRestart()
		}
		return
	}
	x := pipHiddenX
	if pip > 0 {
		x = ffs.pip.PX
		// the window was just moved onto the pip place: give it a frame or two
		ffs.mu.Unlock()
		time.Sleep(150 * time.Millisecond)
		ffs.mu.Lock()
		if ffs.stdin == nil {
			return
		}
	}
	if ffs.pipShown == x {
		return
	}
	if _, err := io.WriteString(ffs.stdin, fmt.Sprintf("coverlay@pip -1 x %d\n", x)); err != nil {
		log.Println("angles: picture in picture command:", err)
		return
	}
	ffs.pipShown = x
}
