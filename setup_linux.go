//go:build linux

package main

/* `wolftv-agent setup` -- installs everything a Linux box needs to run WolfTV
 * without a screen: system packages (any distro with apt, dnf, yum, zypper,
 * pacman or apk), the latest WolfTV client, the ET game data, a config.json,
 * and systemd services for a virtual screen (Xvfb) and the agent.
 *
 * Interactive by default; every question has a flag for unattended use
 * (Docker). Root is only needed for packages and services -- via sudo, asked
 * for right before.
 */

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type setupOpts struct {
	dir, clientDir, paks, resolution, streamKey, streamURL, display, listen, token string
	yes, noPackages, noService, noClient, docker                                   bool
}

var setupIn = bufio.NewReader(os.Stdin)

func ask(o *setupOpts, q, def string) string {
	if o.yes {
		return def
	}
	if def != "" {
		fmt.Printf("%s [%s]: ", q, def)
	} else {
		fmt.Printf("%s: ", q)
	}
	l, _ := setupIn.ReadString('\n')
	if l = strings.TrimSpace(l); l == "" {
		return def
	}
	return l
}

func askYes(o *setupOpts, q string) bool {
	if o.yes {
		return true
	}
	a := strings.ToLower(ask(o, q+" (y/N)", ""))
	return a == "y" || a == "yes" || a == "j" || a == "ja"
}

func step(n int, s string) { fmt.Printf("\n=== %d. %s\n", n, s) }

// runSetup is `wolftv-agent setup [flags]`.
func runSetup(args []string) int {
	o := &setupOpts{}
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.StringVar(&o.dir, "dir", "", "install directory (default /opt/wolftv as root, ~/wolftv otherwise)")
	fs.StringVar(&o.clientDir, "client-dir", "", "use an already installed WolfTV client here (default <dir>/client)")
	fs.StringVar(&o.paks, "paks", "", "folder with pak0.pk3 pak1.pk3 pak2.pk3 (original ET data)")
	fs.StringVar(&o.resolution, "resolution", "720p", "stream resolution: 480p 540p 720p 900p 1080p 1440p 2160p (above 720p needs a GPU, see README; changeable later in the panel)")
	fs.StringVar(&o.streamKey, "stream-key", "", "Twitch stream key (empty = no stream yet)")
	fs.StringVar(&o.streamURL, "stream-url", "", "full RTMP URL instead of a Twitch key")
	fs.StringVar(&o.display, "display", "", "X display for the virtual screen (default: first free from :140)")
	fs.StringVar(&o.listen, "listen", "0.0.0.0:8788", "agent HTTP address")
	fs.StringVar(&o.token, "token", "", "agent token (default: random; at least 16 characters)")
	fs.BoolVar(&o.yes, "yes", false, "no questions: take defaults and the flags")
	fs.BoolVar(&o.noPackages, "no-packages", false, "skip installing system packages")
	fs.BoolVar(&o.noService, "no-service", false, "do not install systemd services")
	fs.BoolVar(&o.noClient, "no-client-download", false, "do not download the WolfTV client")
	fs.BoolVar(&o.docker, "docker", false, "container mode (implies -yes -no-packages -no-service)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if o.docker {
		o.yes, o.noPackages, o.noService = true, true, true
	}
	fmt.Println("WolfTV setup", version, "-- headless Linux (virtual screen, no OBS)")
	if o.dir == "" {
		if os.Geteuid() == 0 {
			o.dir = "/opt/wolftv"
		} else {
			home, _ := os.UserHomeDir()
			o.dir = filepath.Join(home, "wolftv")
		}
		o.dir = ask(o, "Install directory", o.dir)
	}
	o.dir, _ = filepath.Abs(o.dir)
	if o.clientDir == "" {
		o.clientDir = filepath.Join(o.dir, "client")
	}
	if err := os.MkdirAll(o.dir, 0755); err != nil {
		fmt.Println("cannot create", o.dir+":", err)
		return 1
	}

	step(1, "System packages (virtual screen, OpenGL, ffmpeg, PulseAudio for the game sound)")
	if o.noPackages {
		fmt.Println("skipped (-no-packages)")
	} else {
		if err := installPackages(o); err != nil {
			fmt.Println("WARNING:", err)
		}
		installGPUPackages(o)
	}
	missing := []string{}
	for _, b := range []string{"Xvfb", "ffmpeg"} {
		if _, err := exec.LookPath(b); err != nil {
			missing = append(missing, b)
		}
	}
	if len(missing) > 0 {
		fmt.Printf("WARNING: not found: %s -- install them with your package manager (ffmpeg on RHEL/Alma/Rocky: enable RPM Fusion first)\n", strings.Join(missing, ", "))
	}

	step(2, "WolfTV client")
	if o.noClient {
		fmt.Println("skipped (-no-client-download), using", o.clientDir)
	} else if err := installClient(o.clientDir); err != nil {
		fmt.Println("ERROR:", err)
		return 1
	}
	etBin := filepath.Join(o.clientDir, "wolftv."+clientArch())
	if _, err := os.Stat(etBin); err != nil {
		fmt.Println("ERROR: client binary missing:", etBin)
		return 1
	}
	if sh := filepath.Join(o.clientDir, "wolftv-setup.sh"); !o.noPackages {
		if _, err := os.Stat(sh); err == nil {
			fmt.Println("Client libraries (the client's own wolftv-setup.sh):")
			c := exec.Command(sh)
			if o.yes {
				c.Stdin = strings.NewReader("y\n")
			} else {
				c.Stdin = os.Stdin
			}
			c.Stdout, c.Stderr = os.Stdout, os.Stderr
			_ = c.Run()
		}
	}

	step(3, "Game data (pak0.pk3 pak1.pk3 pak2.pk3 from the original ET)")
	if err := installPaks(o); err != nil {
		fmt.Println("ERROR:", err)
		return 1
	}

	step(4, "Agent and config.json")
	agentDir := filepath.Join(o.dir, "agent")
	_ = os.MkdirAll(agentDir, 0755)
	agentBin := filepath.Join(agentDir, "wolftv-agent")
	_, haveAgent := os.Stat(agentBin)
	if self, err := os.Executable(); err == nil && !(o.docker && haveAgent == nil) {
		// (in a container the agent in the volume may be newer -- self-updated)
		if s, _ := filepath.EvalSymlinks(self); s != agentBin {
			if err := copyFile(self, agentBin, 0755); err != nil {
				fmt.Println("ERROR: copy agent:", err)
				return 1
			}
			fmt.Println("agent ->", agentBin)
		}
	}
	if o.display == "" {
		o.display = freeDisplay()
	}
	cfgPath := filepath.Join(agentDir, "config.json")
	token := ""
	if _, err := os.Stat(cfgPath); err == nil {
		fmt.Println("config.json exists -- left unchanged:", cfgPath)
	} else {
		if o.streamURL == "" && o.streamKey == "" && !o.yes {
			o.streamKey = ask(o, "Twitch stream key (dashboard.twitch.tv -> Settings -> Stream; Enter = no stream yet)", "")
		}
		if o.streamURL == "" && o.streamKey != "" {
			o.streamURL = "rtmp://live.twitch.tv/app/" + o.streamKey
		}
		o.resolution = ask(o, "Resolution (720p recommended without a GPU)", o.resolution)
		var err error
		if token, err = writeSetupConfig(cfgPath, o, etBin); err != nil {
			fmt.Println("ERROR:", err)
			return 1
		}
		fmt.Println("written:", cfgPath)
	}

	step(5, "Autostart")
	startSh := filepath.Join(o.dir, "start.sh")
	xvfb, _ := exec.LookPath("Xvfb")
	if xvfb == "" {
		xvfb = "Xvfb"
	}
	screen := headlessScreen // every resolution fits: switchable from the panel
	_ = os.WriteFile(startSh, []byte(fmt.Sprintf(`#!/bin/sh
# WolfTV without systemd: virtual screen + agent (restarted when it exits).
cd %q
%s %s -screen 0 %s -nolisten tcp &
sleep 1
export DISPLAY=%s SDL_AUDIODRIVER=dummy WTV_SUPERVISOR=loop
while true; do ./wolftv-agent config.json; sleep 2; done
`, agentDir, xvfb, o.display, screen, o.display)), 0755)
	switch {
	case o.noService:
		fmt.Println("no services; start with:", startSh)
	case !hasSystemd():
		fmt.Println("no systemd on this box; start with:", startSh)
	default:
		if err := installServices(o, xvfb, screen, agentDir); err != nil {
			fmt.Println("WARNING: services:", err, "-- start by hand with", startSh)
		}
	}

	fmt.Println("\n=== Done")
	fmt.Println("Panel -> Settings: agent URL http://<this server's IP>:" + portOf(o.listen))
	if token != "" {
		fmt.Println("                   agent token", token)
	}
	fmt.Println("Open TCP port", portOf(o.listen), "in the firewall for the panel's IP only.")
	fmt.Println("Look at the screen: xwd -display", o.display, "-root > shot.xwd   (or x11vnc -display", o.display, "-localhost)")
	return 0
}

func portOf(listen string) string {
	if i := strings.LastIndexByte(listen, ':'); i >= 0 {
		return listen[i+1:]
	}
	return "8788"
}

func clientArch() string {
	switch runtime.GOARCH {
	case "arm64":
		return "aarch64"
	case "386":
		return "i386"
	}
	return "x86_64"
}

/* ------------------------------- packages -------------------------------- */

// pkgPlan is the install command and package list (alternatives "a|b") for
// one package manager.
type pkgPlan struct {
	name    string
	refresh []string
	install []string
	pkgs    []string
}

func packagePlans() []pkgPlan {
	return []pkgPlan{
		{"apt-get", []string{"apt-get", "update"}, []string{"env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "--no-install-recommends"},
			[]string{"xvfb", "libgl1-mesa-dri", "ffmpeg", "x11-apps", "ca-certificates", "pulseaudio", "fonts-dejavu-core"}},
		{"dnf", nil, []string{"dnf", "install", "-y"},
			[]string{"xorg-x11-server-Xvfb", "mesa-dri-drivers", "ffmpeg|ffmpeg-free", "xwd|xorg-x11-apps", "pulseaudio", "dejavu-sans-fonts"}},
		{"yum", nil, []string{"yum", "install", "-y"},
			[]string{"xorg-x11-server-Xvfb", "mesa-dri-drivers", "ffmpeg|ffmpeg-free", "xorg-x11-apps", "pulseaudio", "dejavu-sans-fonts"}},
		{"zypper", []string{"zypper", "--non-interactive", "refresh"}, []string{"zypper", "--non-interactive", "install"},
			[]string{"xorg-x11-server-Xvfb|xvfb-run", "Mesa-dri", "ffmpeg-7|ffmpeg-6|ffmpeg-5|ffmpeg-4", "xwd", "pulseaudio", "dejavu-fonts"}},
		{"pacman", []string{"pacman", "-Sy"}, []string{"pacman", "-S", "--noconfirm", "--needed"},
			[]string{"xorg-server-xvfb", "mesa", "ffmpeg", "xorg-xwd", "pulseaudio", "ttf-dejavu"}},
		{"apk", []string{"apk", "update"}, []string{"apk", "add"},
			[]string{"xvfb", "mesa-dri-gallium", "ffmpeg", "xwd", "gcompat", "pulseaudio", "font-dejavu"}},
	}
}

func detectPlan() *pkgPlan {
	for _, p := range packagePlans() {
		if _, err := exec.LookPath(p.name); err == nil {
			p := p
			return &p
		}
	}
	return nil
}

func privCmd(args ...string) (*exec.Cmd, error) {
	if os.Geteuid() == 0 {
		return exec.Command(args[0], args[1:]...), nil
	}
	if _, err := exec.LookPath("sudo"); err != nil {
		return nil, errors.New("not root and no sudo -- run setup as root, or install the packages yourself")
	}
	return exec.Command("sudo", args...), nil
}

func runPriv(args ...string) error {
	c, err := privCmd(args...)
	if err != nil {
		return err
	}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if os.Geteuid() != 0 {
		fmt.Println("$ sudo", strings.Join(args, " "))
	}
	return c.Run()
}

func installPackages(o *setupOpts) error {
	p := detectPlan()
	if p == nil {
		return errors.New("no known package manager (apt, dnf, yum, zypper, pacman, apk) -- install Xvfb, Mesa (software OpenGL) and ffmpeg yourself")
	}
	if p.name == "apk" {
		fmt.Println("NOTE: Alpine uses musl; the WolfTV client is built for glibc. gcompat is installed, but the Docker image is the safer way here.")
	}
	var first []string
	for _, a := range p.pkgs {
		first = append(first, strings.Split(a, "|")[0])
	}
	fmt.Printf("Package manager: %s\nPackages: %s\n", p.name, strings.Join(first, " "))
	if !askYes(o, "Install them now (needs root/sudo)?") {
		fmt.Println("skipped")
		return nil
	}
	if p.refresh != nil {
		_ = runPriv(p.refresh...)
	}
	if err := runPriv(append(append([]string{}, p.install...), first...)...); err == nil {
		return nil
	}
	// one by one, trying the alternatives, so one missing package does not
	// block the rest
	var failed []string
	for _, alt := range p.pkgs {
		ok := false
		for _, name := range strings.Split(alt, "|") {
			if runPriv(append(append([]string{}, p.install...), name)...) == nil {
				ok = true
				break
			}
		}
		if !ok {
			failed = append(failed, alt)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("could not install: %s", strings.Join(failed, ", "))
	}
	return nil
}

/* -------------------------------- client --------------------------------- */

const clientLatestURL = "https://api.github.com/repos/wolffileseu/WolfTV_Client/releases/latest"

func installClient(dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", clientLatestURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "wolftv-agent/"+version)
	resp, err := updateHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub: %v", err)
	}
	var rel releaseInfo
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel)
	resp.Body.Close()
	if err != nil || rel.Tag == "" {
		return fmt.Errorf("GitHub release info: HTTP %d %v", resp.StatusCode, err)
	}
	suffix := "-linux-" + clientArch() + ".tar.gz"
	var a *releaseAsset
	for i := range rel.Assets {
		n := rel.Assets[i].Name
		if strings.HasPrefix(n, "WolfTV-") && strings.HasSuffix(n, suffix) && !strings.Contains(n, "debug") {
			a = &rel.Assets[i]
		}
	}
	if a == nil {
		return fmt.Errorf("release %s has no %s build", rel.Tag, clientArch())
	}
	if v, err := os.ReadFile(filepath.Join(dir, ".wolftv-release")); err == nil && strings.TrimSpace(string(v)) == rel.Tag {
		fmt.Println("client", rel.Tag, "already installed in", dir)
		return nil
	}
	fmt.Printf("downloading %s (%d MB) ...\n", a.Name, a.Size>>20)
	tmp, err := os.CreateTemp("", "wolftv-client-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	hs := sha256.New()
	if _, err := download(ctx, a.URL, io.MultiWriter(tmp, hs), 512<<20); err != nil {
		return err
	}
	if d := strings.TrimPrefix(a.Digest, "sha256:"); d != "" && d != a.Digest {
		if got := hex.EncodeToString(hs.Sum(nil)); got != d {
			return fmt.Errorf("checksum mismatch for %s", a.Name)
		}
		fmt.Println("checksum ok")
	}
	if _, err := tmp.Seek(0, 0); err != nil {
		return err
	}
	if err := extractTarGz(tmp, dir); err != nil {
		return err
	}
	_ = os.WriteFile(filepath.Join(dir, ".wolftv-release"), []byte(rel.Tag+"\n"), 0644)
	fmt.Println("client", rel.Tag, "->", dir)
	return nil
}

// extractTarGz unpacks into dir, refusing paths that leave it; a single
// top-level folder in the archive is stripped.
func extractTarGz(r io.Reader, dir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	type entry struct {
		h    *tar.Header
		data []byte
	}
	var entries []entry
	tr := tar.NewReader(gz)
	top, single := "", true
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(filepath.ToSlash(h.Name), "./")
		if name == "" {
			continue
		}
		first := strings.SplitN(name, "/", 2)[0]
		if top == "" {
			top = first
		} else if first != top {
			single = false
		}
		if !strings.Contains(name, "/") && h.Typeflag != tar.TypeDir {
			single = false
		}
		var b []byte
		if h.Typeflag == tar.TypeReg {
			if b, err = io.ReadAll(io.LimitReader(tr, 1<<30)); err != nil {
				return err
			}
		}
		h.Name = name
		entries = append(entries, entry{h, b})
	}
	root, _ := filepath.Abs(dir)
	for _, e := range entries {
		name := e.h.Name
		if single {
			name = strings.TrimPrefix(strings.TrimPrefix(name, top), "/")
			if name == "" {
				continue
			}
		}
		target := filepath.Join(root, filepath.FromSlash(name))
		if target != root && !strings.HasPrefix(target, root+string(os.PathSeparator)) {
			return fmt.Errorf("archive path leaves the target: %s", e.h.Name)
		}
		switch e.h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			mode := os.FileMode(0644)
			if e.h.Mode&0111 != 0 {
				mode = 0755
			}
			if err := os.WriteFile(target+".new", e.data, mode); err != nil {
				return err
			}
			if err := os.Rename(target+".new", target); err != nil {
				return err
			}
		}
	}
	return nil
}

/* --------------------------------- paks ---------------------------------- */

var pakNames = []string{"pak0.pk3", "pak1.pk3", "pak2.pk3"}

func hasPaks(dir string) bool {
	for _, p := range pakNames {
		if st, err := os.Stat(filepath.Join(dir, p)); err != nil || st.Size() == 0 {
			return false
		}
	}
	return true
}

// findPaks looks for etmain folders with the game data in the usual places.
func findPaks() []string {
	home, _ := os.UserHomeDir()
	roots := []string{home, "/opt", "/usr/local/games", "/usr/share/games", "/srv", "/root", "/data", "/paks"}
	seen := map[string]bool{}
	var out []string
	for _, r := range roots {
		if r == "" {
			continue
		}
		base := strings.Count(filepath.Clean(r), string(os.PathSeparator))
		_ = filepath.WalkDir(r, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return filepath.SkipDir
			}
			if d.IsDir() {
				if strings.Count(p, string(os.PathSeparator))-base > 4 || (strings.HasPrefix(d.Name(), ".") && p != r) {
					return filepath.SkipDir
				}
				if !seen[p] && hasPaks(p) {
					seen[p] = true
					out = append(out, p)
				}
			}
			return nil
		})
	}
	return out
}

func installPaks(o *setupOpts) error {
	dst := filepath.Join(o.clientDir, "etmain")
	if hasPaks(dst) {
		fmt.Println("already there:", dst)
		return nil
	}
	src := o.paks
	if src == "" {
		found := findPaks()
		def := ""
		if len(found) > 0 {
			def = found[0]
			fmt.Println("found:", strings.Join(found, ", "))
		}
		src = ask(o, "Folder with pak0.pk3 pak1.pk3 pak2.pk3", def)
	}
	if src == "" {
		return errors.New("no ET game data: copy pak0.pk3 pak1.pk3 pak2.pk3 from an original Wolfenstein: Enemy Territory into " + dst + " and run setup again")
	}
	if !hasPaks(src) && hasPaks(filepath.Join(src, "etmain")) {
		src = filepath.Join(src, "etmain")
	}
	if !hasPaks(src) {
		return fmt.Errorf("%s does not contain pak0.pk3 pak1.pk3 pak2.pk3", src)
	}
	if err := os.MkdirAll(dst, 0755); err != nil {
		return err
	}
	for _, p := range pakNames {
		if err := copyFile(filepath.Join(src, p), filepath.Join(dst, p), 0644); err != nil {
			return err
		}
	}
	fmt.Println("copied", strings.Join(pakNames, " "), "->", dst)
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(dst+".new", dst)
}

/* -------------------------------- config --------------------------------- */

// headlessETArgs: software rendering on the CPU -- low texture and effect
// settings, and ET capped at the stream frame rate so the encoder keeps CPU.
func headlessETArgs(home string, fps int) []string {
	a := []string{"+set", "fs_homepath", home, "+set", "cl_wtvPort", "8790", "+set", "cl_wtvTitle", "WolfTV-1",
		"+set", "cl_wtvDemo", "1", "+set", "cl_wtvFallback", "1", "+set", "s_initsound", "0", "+set", "db_mode", "2",
		"+set", "r_fullscreen", "0", "+set", "com_maxfps", strconv.Itoa(fps),
		// top-left corner of the (larger) virtual screen; ffmpeg grabs WxH from
		// there. Not 0,0: ET treats the display origin as "undefined" and centres.
		"+set", "r_windowLocation", "0,1,1", "+set", "r_centerWindow", "0",
		// ET:Legacy runs preset_high.cfg on its very first start unless this is set
		"+set", "com_recommendedSet", "1",
		// ETPro writes no cvar backup files; full snapshot rate (game.go etCameraCvars)
		"+set", "b_backupcvars", "0", "+set", "snaps", "40", "+set", "rate", "90000"}
	for _, kv := range [][2]string{{"r_picmip", "2"}, {"r_texturebits", "16"}, {"r_ext_texture_filter_anisotropic", "0"},
		{"r_textureMode", "GL_NEAREST_MIPMAP_NEAREST"}, {"cg_shadows", "0"}, {"r_dynamiclight", "0"}, {"r_flares", "0"},
		{"r_ext_multisample", "0"}, {"r_lodbias", "2"}} {
		a = append(a, "+set", kv[0], kv[1])
	}
	return a
}

func writeSetupConfig(path string, o *setupOpts, etBin string) (string, error) {
	token := o.token
	if len(token) < 16 {
		b := make([]byte, 20)
		_, _ = rand.Read(b)
		token = hex.EncodeToString(b)
	}
	home := filepath.Join(o.dir, "home")
	_ = os.MkdirAll(home, 0755)
	if _, ok := resolutionPresets[o.resolution]; !ok {
		o.resolution = "720p"
	}
	bitrate := 3500
	if o.resolution == "1080p" {
		bitrate = 6000
	}
	type kv struct {
		k string
		v any
	}
	fields := []kv{
		{"_comment", "Written by 'wolftv-agent setup' for a headless Linux server (Xvfb, software OpenGL, no OBS). Keys: README."},
		{"listen", o.listen},
		{"token", token},
		{"et_path", etBin},
		{"et_exe_name", filepath.Base(etBin)},
		{"et_args", headlessETArgs(home, 30)},
		{"resolution", o.resolution},
		{"pipe_addr", "127.0.0.1:8790"},
		{"obs_enabled", false},
		{"stream_url", o.streamURL},
		{"stream_bitrate_kbps", bitrate},
		{"stream_fps", 30},
		{"stream_preset", "veryfast"},
		{"_comment_replay", "Replays play in a second ET; the agent puts its window on air (no OBS needed). On by default with a GPU -- on a CPU-only box both ETs share the cores."},
		{"replay_enabled", (&hwInfo{GPUs: listGPUs()}).realGPU() != nil},
		{"replay_pipe_addr", "127.0.0.1:8791"},
		{"live_homepath", home},
		{"update_mode", "notify"},
		{"log_file", "agent.log"},
	}
	var sb strings.Builder
	sb.WriteString("{\n")
	for i, f := range fields {
		v, _ := json.Marshal(f.v)
		k, _ := json.Marshal(f.k)
		sb.WriteString("  " + string(k) + ": " + string(v))
		if i < len(fields)-1 {
			sb.WriteString(",")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("}\n")
	if err := os.WriteFile(path, []byte(sb.String()), 0600); err != nil {
		return "", err
	}
	return token, nil
}

/* -------------------------------- services -------------------------------- */

func freeDisplay() string {
	for n := 140; n < 200; n++ {
		if _, err := os.Stat(fmt.Sprintf("/tmp/.X11-unix/X%d", n)); err != nil {
			if _, err := os.Stat(fmt.Sprintf("/tmp/.X%d-lock", n)); err != nil {
				return ":" + strconv.Itoa(n)
			}
		}
	}
	return ":140"
}

func hasSystemd() bool {
	st, err := os.Stat("/run/systemd/system")
	return err == nil && st.IsDir()
}

func installServices(o *setupOpts, xvfb, screen, agentDir string) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	xunit := fmt.Sprintf(`[Unit]
Description=WolfTV virtual screen (Xvfb %s)
After=network.target

[Service]
User=%s
ExecStart=%s %s -screen 0 %s -nolisten tcp
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
`, o.display, u.Username, xvfb, o.display, screen)
	// KillMode=process: stopping / restarting the agent leaves ET and ffmpeg
	// running -- the next agent adopts them (no new ET session, no stream gap).
	aunit := fmt.Sprintf(`[Unit]
Description=WolfTV agent
Requires=wolftv-xvfb.service
After=wolftv-xvfb.service network-online.target
Wants=network-online.target

[Service]
User=%s
WorkingDirectory=%s
Environment=DISPLAY=%s SDL_AUDIODRIVER=dummy WTV_SUPERVISOR=systemd
%sExecStart=%s config.json
Restart=always
RestartSec=2
KillMode=process

[Install]
WantedBy=multi-user.target
`, u.Username, agentDir, o.display, gpuGroupsLine(), filepath.Join(agentDir, "wolftv-agent"))
	fmt.Println("systemd services: wolftv-xvfb (virtual screen", o.display+")", "and wolftv-agent, as user", u.Username)
	if !askYes(o, "Install and start them now (needs root/sudo)?") {
		fmt.Println("skipped")
		return nil
	}
	for name, body := range map[string]string{"wolftv-xvfb.service": xunit, "wolftv-agent.service": aunit} {
		c, err := privCmd("tee", "/etc/systemd/system/"+name)
		if err != nil {
			return err
		}
		c.Stdin, c.Stdout, c.Stderr = strings.NewReader(body), io.Discard, os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("write %s: %v", name, err)
		}
	}
	if err := runPriv("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := runPriv("systemctl", "enable", "--now", "wolftv-xvfb.service", "wolftv-agent.service"); err != nil {
		return err
	}
	fmt.Println("running. Logs: journalctl -u wolftv-agent -f   (and", filepath.Join(agentDir, "agent.log")+")")
	return nil
}

/* --------------------------------- GPU ----------------------------------- */

// headlessScreen is the Xvfb screen: 4K, so every resolution preset fits and
// can be switched live from the panel (ET sits in the top-left corner).
const headlessScreen = "3840x2160x24"

// gpuGroupsLine gives the agent (and so ET and ffmpeg) access to the GPU's
// render nodes: the groups that exist on this box.
func gpuGroupsLine() string {
	var g []string
	for _, n := range []string{"video", "render"} {
		if _, err := user.LookupGroup(n); err == nil {
			g = append(g, n)
		}
	}
	if len(g) == 0 {
		return ""
	}
	return "SupplementaryGroups=" + strings.Join(g, " ") + "\n"
}

// gpuPackages: hardware video encoding (VA-API) and VirtualGL (GPU rendering
// without a monitor) for each package manager. VirtualGL is not packaged by
// Debian/Ubuntu: those get the official .deb (vglDebURL).
func gpuPackages(pm string, vendors map[string]bool) []string {
	var p []string
	switch pm {
	case "apt-get":
		p = append(p, "vainfo")
		if vendors["intel"] {
			p = append(p, "intel-media-va-driver|intel-media-va-driver-non-free|i965-va-driver")
		}
		if vendors["amd"] {
			p = append(p, "mesa-va-drivers")
		}
	case "dnf", "yum":
		p = append(p, "VirtualGL", "libva-utils")
		if vendors["intel"] {
			p = append(p, "intel-media-driver|libva-intel-media-driver")
		}
		if vendors["amd"] {
			p = append(p, "mesa-va-drivers")
		}
	case "zypper":
		p = append(p, "VirtualGL", "libva-utils")
		if vendors["intel"] {
			p = append(p, "intel-media-driver")
		}
		if vendors["amd"] {
			p = append(p, "Mesa-libva")
		}
	case "pacman":
		p = append(p, "virtualgl", "libva-utils")
		if vendors["intel"] {
			p = append(p, "intel-media-driver")
		}
		if vendors["amd"] {
			p = append(p, "libva-mesa-driver")
		}
	}
	return p
}

// installGPUPackages: only when the box has a real GPU. The NVIDIA driver
// itself is not installed (distribution- and card-specific): NVENC and
// VirtualGL use it when it is there.
func installGPUPackages(o *setupOpts) {
	h := &hwInfo{GPUs: listGPUs()}
	if h.realGPU() == nil {
		fmt.Println("No GPU found (or only a virtual one): ET renders with Mesa on the CPU, ffmpeg encodes x264. 720p is the sensible maximum.")
		return
	}
	vendors := map[string]bool{}
	for _, g := range h.GPUs {
		vendors[g.Vendor] = true
		fmt.Printf("GPU: %s (%s)\n", g.Name, g.Vendor)
	}
	if vendors["nvidia"] {
		if _, err := exec.LookPath("nvidia-smi"); err != nil {
			fmt.Println("NOTE: NVIDIA GPU without the NVIDIA driver -- install it (and on Docker the NVIDIA Container Toolkit), then run setup again.")
		}
	}
	p := detectPlan()
	if p == nil {
		return
	}
	pkgs := gpuPackages(p.name, vendors)
	if !askYes(o, "Install the GPU packages (VirtualGL, hardware video encoding) too?") {
		return
	}
	for _, alt := range pkgs {
		for _, name := range strings.Split(alt, "|") {
			if runPriv(append(append([]string{}, p.install...), name)...) == nil {
				break
			}
		}
	}
	if p.name == "apt-get" {
		if _, err := exec.LookPath("vglrun"); err != nil {
			if err := installVirtualGLDeb(); err != nil {
				fmt.Println("WARNING: VirtualGL:", err, "-- ET renders on the CPU; hardware encoding still works")
			}
		}
	}
	if _, err := exec.LookPath("vglrun"); err == nil {
		fmt.Println("VirtualGL ready: ET renders on the GPU (panel: Stream quality -> GPU rendering auto)")
	}
}

const vglLatestURL = "https://api.github.com/repos/VirtualGL/virtualgl/releases/latest"

// installVirtualGLDeb installs the official VirtualGL .deb from GitHub.
func installVirtualGLDeb() error {
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64", "386": "i386"}[runtime.GOARCH]
	if arch == "" {
		return fmt.Errorf("no VirtualGL package for %s", runtime.GOARCH)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", vglLatestURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "wolftv-agent/"+version)
	resp, err := updateHTTP.Do(req)
	if err != nil {
		return err
	}
	var rel releaseInfo
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel)
	resp.Body.Close()
	if err != nil {
		return err
	}
	var asset *releaseAsset
	for i := range rel.Assets {
		n := rel.Assets[i].Name
		if strings.HasPrefix(n, "virtualgl_") && strings.HasSuffix(n, "_"+arch+".deb") {
			asset = &rel.Assets[i]
		}
	}
	if asset == nil {
		return fmt.Errorf("no %s .deb in VirtualGL %s", arch, rel.Tag)
	}
	req, _ = http.NewRequestWithContext(ctx, "GET", asset.URL, nil)
	req.Header.Set("User-Agent", "wolftv-agent/"+version)
	resp, err = updateHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	f, err := os.CreateTemp("", "virtualgl-*.deb")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	hs := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, hs), io.LimitReader(resp.Body, 200<<20)); err != nil {
		f.Close()
		return err
	}
	f.Close()
	if d := strings.TrimPrefix(asset.Digest, "sha256:"); d != "" && d != asset.Digest && d != hex.EncodeToString(hs.Sum(nil)) {
		return fmt.Errorf("checksum mismatch for %s", asset.Name)
	}
	_ = os.Chmod(f.Name(), 0644)
	fmt.Println("VirtualGL", rel.Tag, "("+asset.Name+")")
	return runPriv("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "--no-install-recommends", f.Name())
}
