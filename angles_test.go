package main

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScreenCells(t *testing.T) {
	// 4K screen, 720p stream at 1,1: 3 x 3 places, the last ones pulled to the edge
	c := screenCells(3840, 2160, 1, 1, 1280, 720)
	if len(c) != 9 {
		t.Fatalf("720p cells = %d, want 9: %v", len(c), c)
	}
	if c[0] != image.Pt(1, 1) || c[1] != image.Pt(1281, 1) || c[2] != image.Pt(2560, 1) || c[8] != image.Pt(2560, 1440) {
		t.Fatalf("720p cells wrong: %v", c)
	}
	for _, p := range c {
		if p.X+1280 > 3840 || p.Y+720 > 2160 {
			t.Fatalf("cell %v leaves the screen", p)
		}
	}
	// 1080p: 2 x 2
	if c := screenCells(3840, 2160, 1, 1, 1920, 1080); len(c) != 4 || c[3] != image.Pt(1920, 1080) {
		t.Fatalf("1080p cells: %v", c)
	}
	// 2160p fills the screen: only the recorded place
	if c := screenCells(3840, 2160, 0, 0, 3840, 2160); len(c) != 1 {
		t.Fatalf("2160p cells: %v", c)
	}
}

func TestAngleWindowPositions(t *testing.T) {
	cells := []image.Point{{0, 0}, {10, 0}, {20, 0}, {30, 0}}
	p := angleWindowPositions(cells, 3, 2, 0)
	if p[2] != cells[0] || p[1] != cells[1] || p[3] != cells[2] {
		t.Fatalf("program 2: %v", p)
	}
	// pip angle always on cell 1
	p = angleWindowPositions(cells, 4, 3, 1)
	if p[3] != cells[0] || p[1] != cells[1] || p[2] != cells[2] || p[4] != cells[3] {
		t.Fatalf("program 3 pip 1: %v", p)
	}
	p = angleWindowPositions(cells, 3, 1, 3)
	if p[1] != cells[0] || p[3] != cells[1] || p[2] != cells[2] {
		t.Fatalf("program 1 pip 3: %v", p)
	}
	// not enough places: the rest stays where it is
	if p := angleWindowPositions(cells[:2], 3, 1, 0); len(p) != 2 {
		t.Fatalf("2 cells, 3 angles: %v", p)
	}
}

func TestPipLayout(t *testing.T) {
	p := pipLayout(image.Pt(1281, 1), 1280, 720, 30, "br")
	if p.PW != 384 || p.PH != 216 || p.PX != 1280-384-20 || p.PY != 720-216-20 || p.X != 1281 {
		t.Fatalf("br: %+v", p)
	}
	if p := pipLayout(image.Pt(0, 0), 1280, 720, 30, "tl"); p.PX != 20 || p.PY != 20+60 {
		t.Fatalf("tl: %+v", p)
	}
}

func TestFFmpegArgsPip(t *testing.T) {
	o := ffOpts{Display: ":140", X: 1, Y: 1, URL: "rtmp://x/app/K", W: 1280, H: 720, FPS: 30, Kbps: 3500, Preset: "veryfast"}
	plain := strings.Join(ffmpegArgs(o), " ")
	if !strings.Contains(plain, "-nostdin") || strings.Contains(plain, "filter_complex") || !strings.Contains(plain, "-map 1:a") {
		t.Fatalf("without pip: %s", plain)
	}
	o.Pip = pipLayout(image.Pt(1281, 1), 1280, 720, 30, "br")
	a := strings.Join(ffmpegArgs(o), " ")
	for _, want := range []string{":140.0+1281,1", "overlay@pip=x=100000", "-map [vout]", "-map 2:a", "[m]scale=1280:720"} {
		if !strings.Contains(a, want) {
			t.Fatalf("with pip: %q missing in %s", want, a)
		}
	}
	if strings.Contains(a, "-nostdin") {
		t.Fatal("with pip ffmpeg must read commands on stdin")
	}
	// logo: the filter graph keeps its movie source, labels are rewired
	o.Overlay = overlayParts{Logo: true, H: 720}
	a = strings.Join(ffmpegArgs(o), " ")
	if !strings.Contains(a, "movie=logo.png[lg];[m]") || !strings.Contains(a, "[vout]") || strings.Contains(a, "[in]") {
		t.Fatalf("pip + logo: %s", a)
	}
}

func TestBuildAngleArgs(t *testing.T) {
	old := cfg
	defer func() { cfg = old }()
	cfg = Config{EtArgs: []string{"+set", "name", "WolfTV", "+set", "cl_wtvPort", "8790", "+connect", "1.2.3.4:27960"}, PipeAddr: "127.0.0.1:8790"}
	a := strings.Join(buildAngleArgs(3, "5.6.7.8:27960", "pw", image.Pt(2560, 1), true), " ")
	for _, want := range []string{"cl_wtvPort 8801", "cl_wtvTitle WolfTV-A3", "s_initsound 0", "cl_wtvDemo 0", "r_windowLocation 0,2560,1",
		"cl_profile wolftv-angle3", "name WolfTV^7#3"} {
		if !strings.Contains(a, want) {
			t.Fatalf("%q missing in %s", want, a)
		}
	}
	if strings.Contains(a, "1.2.3.4") {
		t.Fatalf("the live connect must be gone: %s", a)
	}
	if strings.Contains(a, "pw") || strings.Contains(a, "+connect") {
		t.Fatalf("a password server is joined over the pipe, not the command line: %s", a)
	}
	if b := strings.Join(buildAngleArgs(3, "5.6.7.8:27960", "", image.Pt(0, 0), false), " "); !strings.HasSuffix(b, "+connect 5.6.7.8:27960") {
		t.Fatalf("no password: connect on the command line: %s", b)
	}
	if !strings.Contains(a, "fs_homepath ") || strings.Contains(a, "cl_wtvEtkey") {
		t.Fatalf("own homepath, no cl_wtvEtkey: %s", a)
	}
	// even with the live homepath on the command line: mods (silEnT, N!tmod)
	// keep their GUID keys there, so an angle must never share it
	cfg.EtArgs = append(cfg.EtArgs, "+set", "fs_homepath", "/live/home")
	a = strings.Join(buildAngleArgs(2, "5.6.7.8:27960", "", image.Pt(0, 0), false), " ")
	if strings.Contains(a, "fs_homepath /live/home") || !strings.Contains(a, "fs_homepath "+angleHomepath(2)) {
		t.Fatalf("angle must use its own homepath: %s", a)
	}
}

func TestAnglePIDMarker(t *testing.T) {
	dir := t.TempDir()
	old := configPath
	configPath = filepath.Join(dir, "config.json")
	defer func() { configPath = old }()
	if anglePIDOwnHome(2, 1234) {
		t.Fatal("no marker: an angle of the old layout")
	}
	_ = os.MkdirAll(angleHomepath(2), 0o755)
	writeAnglePID(2, 1234)
	if !anglePIDOwnHome(2, 1234) || anglePIDOwnHome(2, 99) || anglePIDOwnHome(3, 1234) {
		t.Fatal("marker")
	}
}

func TestAnglesConfigNormalized(t *testing.T) {
	c := anglesConfig{Count: 9, PipCorner: "x", PipSize: 90}.normalized()
	if c.Count != maxAngles || c.PipCorner != "br" || c.PipSize != 45 {
		t.Fatalf("%+v", c)
	}
	if c := (anglesConfig{Count: 0, PipSize: 1}).normalized(); c.Count != 1 || c.PipSize != 20 {
		t.Fatalf("%+v", c)
	}
}

func TestLinkPK3Tree(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(src, "legacy"), 0o755))
	must(os.MkdirAll(filepath.Join(src, "profiles", "x"), 0o755))
	must(os.WriteFile(filepath.Join(src, "legacy", "mod.pk3"), []byte("abc"), 0o644))
	must(os.WriteFile(filepath.Join(src, "legacy", "etkey"), []byte("k"), 0o644))
	must(os.WriteFile(filepath.Join(src, "etkey"), []byte("k"), 0o644))
	must(linkPK3Tree(src, dst))
	if b, err := os.ReadFile(filepath.Join(dst, "legacy", "mod.pk3")); err != nil || string(b) != "abc" {
		t.Fatalf("pk3 not linked: %v %q", err, b)
	}
	for _, p := range []string{"etkey", "legacy/etkey", "profiles"} {
		if _, err := os.Stat(filepath.Join(dst, p)); err == nil {
			t.Fatalf("%s must not be mirrored", p)
		}
	}
	// the live pk3 goes away: the link goes too; the angle's own download stays
	must(os.WriteFile(filepath.Join(dst, "legacy", "own.pk3"), []byte("x"), 0o644))
	must(os.Remove(filepath.Join(src, "legacy", "mod.pk3")))
	must(linkPK3Tree(src, dst))
	if _, err := os.Stat(filepath.Join(dst, "legacy", "mod.pk3")); err == nil {
		t.Fatal("stale link kept")
	}
	if _, err := os.Stat(filepath.Join(dst, "legacy", "own.pk3")); err != nil {
		t.Fatal("own download removed")
	}
}

// The client reports the "follow" argument -- a slot number. The overlay
// text must show the player's name.
func TestProgramTeleFollowingName(t *testing.T) {
	oldSt := st
	defer func() { st = oldSt }()
	st = &instance{name: "live", directs: true}
	ang.Lock()
	oldNames := ang.names
	ang.names = map[int]string{3: "Alice"}
	ang.Unlock()
	defer func() { ang.Lock(); ang.names = oldNames; ang.Unlock() }()

	st.tele.Following = "3"
	if got := programTele().Following; got != "Alice" {
		t.Fatalf("slot 3 -> %q, want Alice", got)
	}
	st.tele.Following, st.curTarget = "5", "Bob"
	if got := programTele().Following; got != "Bob" {
		t.Fatalf("unknown slot -> %q, want the director's pick Bob", got)
	}
	st.tele.Following = "Carol"
	if got := programTele().Following; got != "Carol" {
		t.Fatalf("a name stays: %q", got)
	}
	// the engine's follow state wins: free cam although "following" is stale
	free, three := -1, 3
	st.tele.Following, st.tele.FollowSlot = "3", &free
	if got := programTele().Following; got != "" {
		t.Fatalf("free cam -> %q, want empty", got)
	}
	st.tele.Following, st.tele.FollowSlot = "7", &three
	if got := programTele().Following; got != "Alice" {
		t.Fatalf("following_slot 3 -> %q, want Alice", got)
	}
}

func TestAngleGuard(t *testing.T) {
	g := angleGuardT{blocked: map[string]time.Time{}}
	t0 := time.Unix(1000, 0)
	srv := "1.2.3.4:27960"
	// a kick loop: active, angle joins, live dropped 10 s later -- twice
	for round := 0; round < 2; round++ {
		base := t0.Add(time.Duration(round) * time.Minute)
		g.observe(srv, "active", true, true, base)
		g.started(srv, base.Add(2*time.Second))
		g.observe(srv, "active", true, true, base.Add(5*time.Second))
		msg := g.observe(srv, "disconnected", true, true, base.Add(10*time.Second))
		if (msg != "") != (round == 1) {
			t.Fatalf("round %d: msg %q", round, msg)
		}
	}
	if !g.blockedLocked(srv, t0.Add(time.Hour)) || g.blockedLocked("5.6.7.8:27960", t0.Add(time.Hour)) {
		t.Fatal("block")
	}
	if g.blockedLocked(srv, t0.Add(angleBlockFor+time.Hour)) {
		t.Fatal("block did not expire")
	}
	// a drop long after the angle joined is not the angle's fault
	h := angleGuardT{blocked: map[string]time.Time{}}
	for round := 0; round < 3; round++ {
		base := t0.Add(time.Duration(round) * 10 * time.Minute)
		h.observe(srv, "active", true, true, base)
		h.started(srv, base)
		h.observe(srv, "active", true, true, base.Add(time.Minute))
		if msg := h.observe(srv, "disconnected", true, true, base.Add(2*time.Minute)); msg != "" {
			t.Fatalf("late drop blocked: %q", msg)
		}
	}
}

func TestRemoveSharedKeys(t *testing.T) {
	live, a2, a3 := t.TempDir(), t.TempDir(), t.TempDir()
	w := func(dir, rel, data string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w(live, "nitmod/nkey.dat", "LIVEKEY")
	w(live, "etmain/etkey", "ETKEY-LIVE")
	w(a2, "nitmod/nkey.dat", "LIVEKEY")      // copied -> removed
	w(a2, "etmain/etkey", "ETKEY-A2")        // own -> kept
	w(a2, "nitmod/etconfig.cfg", "same cfg") // not a key -> kept
	w(live, "nitmod/etconfig.cfg", "same cfg")
	w(a3, "etmain/etkey", "ETKEY-A2") // same as angle 2 -> removed
	got := removeSharedKeys(a2, []string{live})
	if len(got) != 1 || got[0].rel != filepath.Join("nitmod", "nkey.dat") {
		t.Fatalf("a2: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(a2, "etmain", "etkey")); err != nil {
		t.Fatal("own etkey removed")
	}
	if _, err := os.Stat(filepath.Join(a2, "nitmod", "etconfig.cfg")); err != nil {
		t.Fatal("cfg removed")
	}
	if got := removeSharedKeys(a3, []string{live, a2}); len(got) != 1 || got[0].from != a2 {
		t.Fatalf("a3: %+v", got)
	}
	if !isKeyFile("nkey.dat") || !isKeyFile("etkey") || isKeyFile("etconfig.cfg") {
		t.Fatal("isKeyFile")
	}
}

func TestAngleBackoff(t *testing.T) {
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for n, w := range want {
		if got := angleBackoff(n); got != w {
			t.Errorf("angleBackoff(%d) = %v, want %v", n, got, w)
		}
	}
}

func TestAngleGuardServerRestart(t *testing.T) {
	g := angleGuardT{blocked: map[string]time.Time{}}
	t0 := time.Unix(1000, 0)
	srv := "1.2.3.4:27960"
	for round := 0; round < 3; round++ {
		base := t0.Add(time.Duration(round) * time.Minute)
		g.observe(srv, "active", true, true, base)
		g.started(srv, base.Add(2*time.Second))
		// the server restarts: the angle is gone too
		if msg := g.observe(srv, "disconnected", true, false, base.Add(10*time.Second)); msg != "" {
			t.Fatalf("server restart blocked angles: %q", msg)
		}
	}
}

func TestKeyFilesAndSameDir(t *testing.T) {
	if isKeyFile("hunkusage.dat") || isKeyFile("servercache.dat") || !isKeyFile("xmodguid.dat") {
		t.Fatal("isKeyFile caches")
	}
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "etkey"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := removeSharedKeys(d, []string{d}); got != nil {
		t.Fatalf("same dir: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(d, "etkey")); err != nil {
		t.Fatal("key in the live folder removed")
	}
}
