package main

/* ---------------------- ffmpeg streaming (no OBS) --------------------------
 *
 * On a headless Linux server OBS is too heavy (it composites on the CPU as
 * well). With obs_enabled false and stream_url set, the agent streams the ET
 * screen itself: ffmpeg grabs the X display ET draws into (Xvfb), encodes
 * x264 and pushes FLV/RTMP to Twitch. No scenes and no overlay; the audio
 * track is silence (a headless box has no sound card; Twitch wants audio).
 *
 * Like ET, ffmpeg survives an agent restart / update: the new agent finds the
 * running ffmpeg by its command line (same stream URL) and adopts it instead
 * of starting a second stream.
 */

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
}

var ffs = &ffStreamState{kick: make(chan struct{}, 1)}

// ffmpegStreamOn: the agent streams with ffmpeg (no OBS, stream_url set).
func ffmpegStreamOn() bool {
	return !obsOn() && cfg.StreamURL != "" && runtime.GOOS == "linux"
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

// x11Input turns $DISPLAY into ffmpeg's x11grab input ("host:N.S+0,0").
func x11Input(display string) string {
	if display == "" {
		display = ":0"
	}
	if i := strings.LastIndexByte(display, ':'); i >= 0 && !strings.Contains(display[i:], ".") {
		display += ".0"
	}
	return display + "+0,0"
}

// ffmpegArgs builds the command line. Pure (tested).
func ffmpegArgs(display, streamURL string, w, h, fps, kbps int, preset string) []string {
	return []string{
		"-hide_banner", "-loglevel", "warning", "-nostdin",
		"-thread_queue_size", "512",
		"-f", "x11grab", "-draw_mouse", "0", "-framerate", strconv.Itoa(fps),
		"-video_size", fmt.Sprintf("%dx%d", w, h), "-i", x11Input(display),
		"-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=44100",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", preset, "-pix_fmt", "yuv420p",
		"-b:v", strconv.Itoa(kbps) + "k", "-maxrate", strconv.Itoa(kbps) + "k",
		"-bufsize", strconv.Itoa(2*kbps) + "k",
		"-g", strconv.Itoa(2 * fps), "-keyint_min", strconv.Itoa(2 * fps), "-sc_threshold", "0",
		"-c:a", "aac", "-b:a", "128k", "-ar", "44100",
		"-f", "flv", streamURL,
	}
}

// findRunningFFmpeg returns the PID of an ffmpeg already pushing to our
// stream URL (left by a previous agent), 0 if none. Linux /proc.
func findRunningFFmpeg(streamURL string) int {
	procs, _ := os.ReadDir("/proc")
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		b, err := os.ReadFile("/proc/" + p.Name() + "/cmdline")
		if err != nil || len(b) == 0 {
			continue
		}
		args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		if !strings.Contains(filepath.Base(args[0]), "ffmpeg") {
			continue
		}
		for _, a := range args[1:] {
			if a == streamURL {
				return pid
			}
		}
	}
	return 0
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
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

func ffmpegStreaming() bool {
	ffs.mu.Lock()
	defer ffs.mu.Unlock()
	return ffs.pid > 0 && pidAlive(ffs.pid)
}

func ffmpegStatus() map[string]any {
	ffs.mu.Lock()
	defer ffs.mu.Unlock()
	m := map[string]any{"mode": "ffmpeg", "target": maskStreamURL(cfg.StreamURL), "wanted": ffs.want,
		"running": ffs.pid > 0 && pidAlive(ffs.pid), "restarts": ffs.restarts}
	if !ffs.since.IsZero() && ffs.pid > 0 {
		m["uptime_sec"] = int(time.Since(ffs.since).Seconds())
	}
	if ffs.lastErr != "" {
		m["last_error"] = ffs.lastErr
	}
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
		args := ffmpegArgs(os.Getenv("DISPLAY"), cfg.StreamURL, w, h, cfg.StreamFPS, cfg.StreamBitrateKbps, cfg.StreamPreset)
		c := exec.Command(path, args...)
		tail := &tailBuffer{n: 2048}
		c.Stderr = tail
		if err := c.Start(); err != nil {
			ffs.mu.Lock()
			ffs.lastErr = "ffmpeg did not start: " + err.Error()
			ffs.mu.Unlock()
			log.Println("stream:", "ffmpeg did not start:", err)
			time.Sleep(backoff)
			continue
		}
		ffs.mu.Lock()
		ffs.cmd, ffs.pid, ffs.since = c, c.Process.Pid, time.Now()
		ffs.mu.Unlock()
		log.Printf("stream: ffmpeg pid %d -> %s (%dx%d %d fps %d kbit/s %s, display %s)",
			c.Process.Pid, maskStreamURL(cfg.StreamURL), w, h, cfg.StreamFPS, cfg.StreamBitrateKbps, cfg.StreamPreset, os.Getenv("DISPLAY"))
		goGuarded("ffmpeg-wait", func() {
			err := c.Wait()
			msg := tail.String()
			if i := strings.LastIndexByte(msg, '\n'); i >= 0 && len(msg)-i > 3 {
				msg = msg[i+1:]
			}
			msg = strings.ReplaceAll(msg, cfg.StreamURL, maskStreamURL(cfg.StreamURL))
			ffs.mu.Lock()
			if ffs.cmd == c {
				ffs.cmd, ffs.pid = nil, 0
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

// setupFFmpegStream starts the stream loop; after an agent restart with a
// running broadcast the stream is wanted again (and an old ffmpeg adopted).
func setupFFmpegStream() {
	if !ffmpegStreamOn() {
		if !obsOn() && cfg.StreamURL == "" {
			log.Println("stream: no OBS and no stream_url -- ET only, nothing is streamed")
		}
		return
	}
	if cfg.StreamFPS <= 0 {
		cfg.StreamFPS = 30
	}
	if cfg.StreamBitrateKbps <= 0 {
		cfg.StreamBitrateKbps = 3500
	}
	if cfg.StreamPreset == "" {
		cfg.StreamPreset = "veryfast"
	}
	goGuarded("ffmpeg-stream", ffmpegLoop)
	st.mu.Lock()
	desired := st.desired
	st.mu.Unlock()
	if desired {
		ffmpegStreamStart()
	}
}
