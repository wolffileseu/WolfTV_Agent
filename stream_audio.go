package main

/* ----------------------- game sound for ffmpeg streaming -------------------
 *
 * Without OBS the stream needs the game's own sound.
 *
 * Linux (headless): the agent runs a private PulseAudio server with one
 * virtual sound card (a null sink "wolftv"). The live ET plays into it
 * (SDL_AUDIODRIVER=pulseaudio, s_initsound 1), ffmpeg records its monitor.
 * The server is started detached, so like ET and ffmpeg it survives agent
 * restarts and updates; the next agent finds its socket and reuses it. The
 * replay ET stays silent (replays are not part of an ffmpeg stream).
 *
 * Windows: ET plays to the default playback device -- the virtual cable of
 * the OBS setup ("CABLE Input"); ffmpeg records the cable's output
 * (audio_input, default "CABLE Output") through DirectShow.
 *
 * No sound source found: a silent track as before, with the reason in the
 * log, /status and the panel.
 */

import (
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const pulseSink = "wolftv"

var streamAudio struct {
	sync.Mutex
	server string // Linux: "unix:<socket>" of our PulseAudio, "" = none
	device string // Windows: DirectShow device name
	desc   string // for /status and the panel
}

func pulseDir() string {
	d, _ := filepath.Abs(filepath.Dir(configPath))
	return filepath.Join(d, "pulse")
}

func pulseSocket() string { return filepath.Join(pulseDir(), "native") }

func pulseUp(sock string) bool {
	c, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// pulseArgs: a minimal PulseAudio -- no config files, one null sink, one
// socket that only this agent's processes use.
func pulseArgs(sock string) []string {
	return []string{"-n", "--daemonize=no", "--exit-idle-time=-1", "--use-pid-file=no", "--disallow-exit",
		"--log-target=stderr", "--log-level=error",
		"-L", "module-null-sink sink_name=" + pulseSink + " rate=48000 sink_properties=device.description=WolfTV",
		"-L", "module-native-protocol-unix socket=" + sock + " auth-anonymous=1",
		"-L", "module-always-sink"}
}

// setupStreamAudio finds or starts the sound source. Cheap when it is up.
func setupStreamAudio() {
	if !ffmpegStreamOn() {
		return
	}
	switch runtime.GOOS {
	case "linux":
		setupPulse()
	case "windows":
		setupDshowAudio()
	}
}

func setupPulse() {
	sock := pulseSocket()
	set := func(server, desc string) {
		streamAudio.Lock()
		changed := streamAudio.desc != desc
		streamAudio.server, streamAudio.desc = server, desc
		streamAudio.Unlock()
		if changed {
			log.Println("stream audio:", desc)
		}
	}
	if pulseUp(sock) {
		set("unix:"+sock, "game sound (PulseAudio, virtual sound card "+pulseSink+")")
		return
	}
	bin, err := exec.LookPath("pulseaudio")
	if err != nil {
		set("", "silent: PulseAudio is not installed -- run `wolftv-agent setup` again (or install pulseaudio)")
		return
	}
	_ = os.MkdirAll(pulseDir(), 0700)
	_ = os.Remove(sock)
	c := exec.Command(bin, pulseArgs(sock)...)
	c.Env = append(os.Environ(), "PULSE_RUNTIME_PATH="+pulseDir(), "PULSE_STATE_PATH="+pulseDir(),
		"XDG_RUNTIME_DIR="+pulseDir(), "HOME="+pulseDir())
	tail := &tailBuffer{n: 1024}
	c.Stdout, c.Stderr = nil, tail
	detach(c) // survives agent restarts, like ET
	if err := c.Start(); err != nil {
		set("", "silent: PulseAudio did not start: "+err.Error())
		return
	}
	go func() { _ = c.Wait() }()
	for i := 0; i < 50 && !pulseUp(sock); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if !pulseUp(sock) {
		set("", "silent: PulseAudio did not come up: "+lastLine(tail.String()))
		return
	}
	set("unix:"+sock, "game sound (PulseAudio, virtual sound card "+pulseSink+")")
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if s == "" {
		return "no output"
	}
	return s
}

var dshowAudioRe = regexp.MustCompile(`"([^"]+)"\s*\(audio\)`)

// dshowAudioDevices parses `ffmpeg -list_devices true -f dshow -i dummy`.
func dshowAudioDevices(out string) []string {
	var d []string
	for _, m := range dshowAudioRe.FindAllStringSubmatch(out, -1) {
		d = append(d, m[1])
	}
	return d
}

// pickDshowDevice: the device whose name contains want (case-insensitive);
// "" = none.
func pickDshowDevice(devs []string, want string) string {
	w := strings.ToLower(strings.TrimSpace(want))
	for _, d := range devs {
		if w != "" && strings.Contains(strings.ToLower(d), w) {
			return d
		}
	}
	return ""
}

func setupDshowAudio() {
	want := cfg.AudioInput
	if want == "" {
		want = "CABLE Output"
	}
	desc, dev := "", ""
	if bin := ffmpegBin(); bin != "" {
		out, _ := runBounded(15*time.Second, bin, "-hide_banner", "-list_devices", "true", "-f", "dshow", "-i", "dummy")
		devs := dshowAudioDevices(string(out))
		if dev = pickDshowDevice(devs, want); dev != "" {
			desc = "game sound (" + dev + ")"
		} else {
			desc = "silent: no recording device matching \"" + want + "\" (audio_input) -- found: " + strings.Join(devs, ", ")
		}
	} else {
		desc = "silent: ffmpeg not found"
	}
	streamAudio.Lock()
	streamAudio.device, streamAudio.desc = dev, desc
	streamAudio.Unlock()
	log.Println("stream audio:", desc)
}

// ffmpegAudioInput returns the ffmpeg input args for the sound and the extra
// environment ffmpeg needs. Falls back to silence.
func ffmpegAudioInput() (args, env []string) {
	streamAudio.Lock()
	server, dev := streamAudio.server, streamAudio.device
	streamAudio.Unlock()
	switch {
	case server != "":
		return []string{"-thread_queue_size", "1024", "-f", "pulse", "-i", pulseSink + ".monitor"}, []string{"PULSE_SERVER=" + server}
	case dev != "":
		return []string{"-thread_queue_size", "1024", "-f", "dshow", "-i", "audio=" + dev}, nil
	}
	return []string{"-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=48000"}, nil
}

// etSoundEnv is the environment and extra args for an ET launch in ffmpeg
// mode on Linux: the live ET plays into our sound card, the replay ET is
// silent. nil, nil = leave ET as configured (OBS mode, Windows).
func etSoundEnv(live bool) (env, args []string) {
	if runtime.GOOS != "linux" || !ffmpegStreamOn() {
		return nil, nil
	}
	if !live {
		return []string{"SDL_AUDIODRIVER=dummy"}, nil
	}
	setupStreamAudio()
	streamAudio.Lock()
	server := streamAudio.server
	streamAudio.Unlock()
	if server == "" {
		return []string{"SDL_AUDIODRIVER=dummy"}, nil
	}
	return []string{"SDL_AUDIODRIVER=pulseaudio", "PULSE_SERVER=" + server, "PULSE_SINK=" + pulseSink},
		[]string{"+set", "s_initsound", "1"}
}

func streamAudioDesc() string {
	streamAudio.Lock()
	defer streamAudio.Unlock()
	return streamAudio.desc
}
