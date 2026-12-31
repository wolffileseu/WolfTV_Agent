package main

/* ------------------------------ camera angles ------------------------------
 *
 * One broadcast, several cameras on the same server ("angles"). Angle 1 is
 * the live instance (st); angles 2..4 are extra ET clients the agent starts
 * next to it, connected to the same server as spectators, each following
 * another player. Exactly one angle is on air (the "program"); with the
 * agent's own stream a second one can be shown small (picture in picture).
 *
 * Cutting between angles is a hard cut onto a camera that already follows its
 * player -- no camera flight. With "auto" the director (director.go) does it:
 * when it picks a new target it cuts to the angle that already follows that
 * player, or points a free angle at it and cuts once that angle is there; the
 * angles that are off air are kept on the next-hottest players (pre-roll).
 *
 * How the cut reaches the picture:
 *   - OBS: one scene per angle (scene_live for angle 1, scene_angles for 2..4,
 *     each with a window capture of that angle's window "WolfTV-A<n>").
 *   - the agent's own stream (Linux, Xvfb): every angle window has its own
 *     place on the large virtual screen; the program angle is moved onto the
 *     rectangle ffmpeg records, the picture-in-picture angle onto a second one
 *     (screen_linux.go, stream_ffmpeg.go).
 * Only angle 1 plays sound (s_initsound 0 elsewhere, like the replay ET).
 *
 * Settings live in angles.json (panel: Director page) and apply live.
 */

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxAngles = 4

type anglesConfig struct {
	Count     int    `json:"count"`      // 1 = one camera (off), 2..4
	Auto      bool   `json:"auto"`       // the director cuts between the angles
	Pip       bool   `json:"pip"`        // picture in picture allowed (agent's own stream)
	PipAuto   bool   `json:"pip_auto"`   // the director shows a second hot player small
	PipCorner string `json:"pip_corner"` // br | bl | tr | tl
	PipSize   int    `json:"pip_size"`   // width in % of the picture, 20..45
}

func defaultAnglesConfig() anglesConfig {
	return anglesConfig{Count: 1, Auto: true, Pip: false, PipAuto: true, PipCorner: "br", PipSize: 30}
}

func (c anglesConfig) normalized() anglesConfig {
	if c.Count < 1 {
		c.Count = 1
	}
	if c.Count > maxAngles {
		c.Count = maxAngles
	}
	switch c.PipCorner {
	case "br", "bl", "tr", "tl":
	default:
		c.PipCorner = "br"
	}
	if c.PipSize < 20 {
		c.PipSize = 20
	}
	if c.PipSize > 45 {
		c.PipSize = 45
	}
	return c
}

var ang struct {
	sync.Mutex
	cfg         anglesConfig
	insts       []*instance // angle 2.. (index 0 = angle 2)
	program     int         // angle on air (1..n)
	pip         int         // angle shown small, 0 = none
	pipSince    time.Time
	lastCut     time.Time
	manualUntil time.Time // a manual cut/pip from the panel holds until then
	cutBusy     bool
	pos         map[int]image.Point // where each angle window sits (agent's own stream)
	lastErr     string
	sceneDirty  bool           // the last cut's OBS scene switch failed: retried by the angle loop
	cutTo       int            // angle a pending cut waits for (prepAngles leaves it alone)
	names       map[int]string // slot -> player name (from the last player query)
}

func anglesFile() string { return filepath.Join(agentDir(), "angles.json") }

func loadAngles() {
	c := defaultAnglesConfig()
	if b, err := os.ReadFile(anglesFile()); err == nil {
		if err := json.Unmarshal(b, &c); err != nil {
			log.Printf("angles: angles.json unreadable (%v) -- one camera", err)
			c = defaultAnglesConfig()
		}
	}
	ang.Lock()
	ang.cfg = c.normalized()
	ang.program = 1
	ang.Unlock()
}

func saveAngles(c anglesConfig) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := anglesFile() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, anglesFile())
}

func anglesCfg() anglesConfig {
	ang.Lock()
	defer ang.Unlock()
	return ang.cfg
}

// anglesSupported: angles need a picture the agent can cut -- OBS scenes, or
// the agent's own stream on an X screen.
func anglesSupported() (bool, string) {
	if obsOn() {
		return true, ""
	}
	if ffmpegStreamOn() && screenSupported {
		return true, ""
	}
	if ffmpegStreamOn() {
		return false, "the agent's own stream on Windows records one window -- angles need OBS here"
	}
	return false, "angles need OBS or the agent's own stream (stream target)"
}

// anglesCount: how many angles run (1 when the feature is off or unsupported).
func anglesCount() int {
	if ok, _ := anglesSupported(); !ok {
		return 1
	}
	return anglesCfg().Count
}

func anglesAuto() bool {
	c := anglesCfg()
	return c.Auto && anglesCount() > 1
}

func angleTitle(k int) string {
	if k <= 1 {
		if t := argValue(cfg.EtArgs, "cl_wtvTitle"); t != "" {
			return t
		}
		return "WolfTV-1"
	}
	return fmt.Sprintf("WolfTV-A%d", k)
}

func angleScene(k int) string {
	if k <= 1 {
		return cfg.SceneLive
	}
	if i := k - 2; i < len(cfg.SceneAngles) && cfg.SceneAngles[i] != "" {
		return cfg.SceneAngles[i]
	}
	return fmt.Sprintf("%s %d", cfg.SceneLive, k)
}

func anglePipeAddr(k int) string {
	host, port, err := net.SplitHostPort(cfg.PipeAddr)
	if err != nil {
		host, port = "127.0.0.1", "8790"
	}
	base := cfg.AnglePipeBase
	if base <= 0 {
		p, _ := strconv.Atoi(port)
		base = p + 10
	}
	return net.JoinHostPort(host, strconv.Itoa(base+k-2))
}

// angleInst returns angle k's instance (nil if it does not exist).
func angleInst(k int) *instance {
	if k <= 1 {
		return st
	}
	ang.Lock()
	defer ang.Unlock()
	if i := k - 2; i < len(ang.insts) {
		return ang.insts[i]
	}
	return nil
}

// angleInstances: the extra angle instances (for the stray-ET guard).
func angleInstances() []*instance {
	ang.Lock()
	defer ang.Unlock()
	return append([]*instance(nil), ang.insts...)
}

func angleProgram() int {
	n := anglesCount()
	ang.Lock()
	defer ang.Unlock()
	if ang.program < 1 || ang.program > n {
		return 1
	}
	return ang.program
}

// angleView: what the screen loop needs (program, pip, count, pip settings).
func angleView() (program, pip, n int, c anglesConfig) {
	n = anglesCount()
	ang.Lock()
	defer ang.Unlock()
	program, pip, c = ang.program, ang.pip, ang.cfg
	if program < 1 || program > n {
		program = 1
	}
	if pip > n || pip == program || !c.Pip {
		pip = 0
	}
	return program, pip, n, c
}

// angleWindowPositions places the angles on the X screen: the program angle
// on the recorded rectangle (cell 0), the picture-in-picture angle on cell 1,
// the rest on the remaining cells. Pure (tested).
func angleWindowPositions(cells []image.Point, n, program, pip int) map[int]image.Point {
	out := map[int]image.Point{}
	if len(cells) == 0 {
		return out
	}
	out[program] = cells[0]
	used := 1
	if pip > 0 && pip != program && len(cells) > 1 {
		out[pip] = cells[1]
		used = 2
	}
	for k := 1; k <= n; k++ {
		if _, ok := out[k]; ok {
			continue
		}
		if used >= len(cells) {
			break
		}
		if used == 1 && pip > 0 && len(cells) > 1 {
			used = 2 // cell 1 stays the pip cell
		}
		out[k] = cells[used]
		used++
	}
	return out
}

// screenCells cuts the virtual screen into stream-sized places, starting at
// the recorded rectangle. The last column/row is pulled in to the screen edge
// (a 1-pixel overlap with its neighbour does not matter). Pure (tested).
func screenCells(sw, sh, ox, oy, w, h int) []image.Point {
	axis := func(size, o, step int) []int {
		var v []int
		for c := 0; ; c++ {
			x := o + c*step
			if x+step > size {
				x = size - step
				if len(v) > 0 && x < v[len(v)-1]+step-8 {
					break
				}
			}
			if x < 0 {
				break
			}
			v = append(v, x)
			if x+step >= size {
				break
			}
		}
		return v
	}
	var cells []image.Point
	for _, y := range axis(sh, oy, h) {
		for _, x := range axis(sw, ox, w) {
			cells = append(cells, image.Pt(x, y))
		}
	}
	return cells
}

// angleCellsNow: the cells for the current screen and stream size.
func angleCellsNow() []image.Point {
	sw, sh := screenSize()
	if sw <= 0 || sh <= 0 {
		sw, sh = 3840, 2160
	}
	w, h := streamSize()
	x, y := etWindowOffset(cfg.EtArgs)
	return screenCells(sw, sh, x, y, w, h)
}

func angleName(k int) string {
	base := argValue(cfg.EtArgs, "name")
	if base == "" {
		base = "WolfTV"
	}
	return fmt.Sprintf("%s^7#%d", base, k)
}

// buildAngleArgs: angle k's ET args, derived from the live args like the
// replay instance's (same homepath and pk3s, own profile, pipe and window, no
// sound, no demo recording), connected to the live instance's server.
func buildAngleArgs(k int, server, password string, at image.Point, placeWindow bool) []string {
	out := withResolution(cfg.EtArgs, cfg.Resolution)
	out = stripArg(out, "+connect")
	out = withETCameraCvars(out) // also for et_args written before they were in the templates
	// Servers refuse a second client with the same identity: ET:Legacy by the
	// etkey, mods like silEnT ("duplicate guid") and N!tmod ("Duplicate
	// NGUID") by their own key files in the homepath's mod folder (mods may
	// not read the etkey). So every angle runs from its own homepath with the
	// live pk3s linked in (prepareAngleHome): own etkey, own mod keys.
	out = setArg(out, "fs_homepath", angleHomepath(k))
	_, port, _ := net.SplitHostPort(anglePipeAddr(k))
	out = setArg(out, "cl_wtvPort", port)
	out = setArg(out, "cl_wtvTitle", angleTitle(k))
	out = setArg(out, "cl_wtvDemo", "0")
	out = setArg(out, "cl_wtvFallback", "0")
	out = setArg(out, "s_initsound", "0")
	out = setArg(out, "db_mode", "1")
	out = setArg(out, "logfile", "0")
	out = setArg(out, "name", angleName(k))
	profile := fmt.Sprintf("wolftv-angle%d", k)
	out = setArg(out, "cl_profile", profile)
	out = setArg(out, "com_pidfile", "profiles/"+profile+"/profile.pid")
	if placeWindow {
		out = setArg(out, "r_windowLocation", fmt.Sprintf("0,%d,%d", at.X, at.Y))
	}
	out = stripArg(out, "+password")
	if password != "" {
		return out // joins over its pipe (pendingConnect): no password in the process list
	}
	return append(out, "+connect", server)
}

// angleReadyLocked: the angle is on the server as a spectator and can go on
// air. Caller holds in.mu.
func (in *instance) angleReadyLocked() bool {
	return in.runningLocked() && in.pipeUp && in.tele.State == "active" && in.specSent &&
		time.Since(in.activeSince) > 2*time.Second
}

func (in *instance) followSlotLocked() int {
	if in.tele.FollowSlot == nil {
		return -1
	}
	return *in.tele.FollowSlot
}

// angleSnapshot of one angle for status/decisions.
type angleSnap struct {
	K         int
	Ready     bool
	Running   bool
	Slot      int
	Following string
	State     string
	Map       string
	Pending   bool // a follow was sent and the camera has not reported it yet
	Target    int  // where a pending follow goes
}

// snapAngles reads every angle. heldSt: the caller holds st.mu.
func snapAngles(heldSt bool) []angleSnap {
	n := anglesCount()
	out := make([]angleSnap, 0, n)
	for k := 1; k <= n; k++ {
		in := angleInst(k)
		if in == nil {
			out = append(out, angleSnap{K: k, Slot: -1})
			continue
		}
		if !(k == 1 && heldSt) {
			in.mu.Lock()
		}
		s := angleSnap{K: k, Ready: in.angleReadyLocked(), Running: in.runningLocked(), Slot: in.followSlotLocked(),
			Following: in.tele.Following, State: in.tele.State, Map: in.tele.Map}
		if k > 1 && in.curTargetSlot >= 0 && in.curTargetSlot != s.Slot && time.Since(in.lastSwitch) < 3*time.Second {
			s.Pending, s.Target = true, in.curTargetSlot // its status still names the old player
		}
		if k == 1 && heldSt && st.curTarget != "" && s.Slot == st.curTargetSlot {
			s.Following = st.curTarget
		}
		if k == 1 && !in.specSent && in.tele.State == "active" {
			s.Ready = false
		}
		if !(k == 1 && heldSt) {
			in.mu.Unlock()
		}
		out = append(out, s)
	}
	ang.Lock()
	for i := range out {
		if out[i].Slot < 0 {
			out[i].Following = "" // free cam
		}
		if n, ok := ang.names[out[i].Slot]; ok && out[i].Slot >= 0 {
			out[i].Following = n // the client reports what "follow" was given: the slot number
		}
	}
	ang.Unlock()
	return out
}

/* --------------------------------- cutting -------------------------------- */

// angleSetProgram puts angle k on air. Never called with st.mu or an angle's
// mu held (it may talk to OBS).
func angleSetProgram(k int, why string) error {
	n := anglesCount()
	if k < 1 || k > n {
		return errStr(fmt.Sprintf("no angle %d (%d running)", k, n))
	}
	ang.Lock()
	prev := ang.program
	ang.program = k
	if ang.pip == k {
		ang.pip = 0
	}
	ang.lastCut = time.Now()
	ang.Unlock()
	if prev == k {
		return nil
	}
	log.Printf("angles: cut %d -> %d (%s)", prev, k, why)
	if obsOn() {
		if replay.onAir() {
			// the replay cuts back to "live" = this angle's scene: give that
			// scene its picture in picture now, it is not on air yet
			obsPipKick()
			return nil
		}
		// the new scene gets its picture in picture before it goes on air
		if err := obsPipSync(); err != nil {
			log.Println("angles: picture in picture in OBS:", err)
		}
		if err := setScene(angleScene(k)); err != nil {
			ang.Lock()
			ang.lastErr = "OBS scene " + angleScene(k) + ": " + err.Error()
			ang.sceneDirty = true
			ang.Unlock()
			log.Println("angles:", err)
			return err
		}
		ang.Lock()
		ang.sceneDirty = false
		ang.Unlock()
	}
	kickScreen()
	// the director's idea of what is on air follows the cut
	in := angleInst(k)
	if in == nil {
		return nil
	}
	if k != 1 {
		in.mu.Lock()
	} else {
		st.mu.Lock()
	}
	slot := in.followSlotLocked()
	if k != 1 {
		in.mu.Unlock()
		st.mu.Lock()
	}
	if slot >= 0 && slot != st.curTargetSlot {
		ang.Lock()
		name := ang.names[slot]
		ang.Unlock()
		st.curTargetSlot, st.curTarget = slot, name
	}
	st.mu.Unlock()
	return nil
}

func angleSetPip(k int, why string) {
	ang.Lock()
	if k == ang.program {
		k = 0
	}
	if ang.pip == k {
		ang.Unlock()
		return
	}
	prev := ang.pip
	ang.pip = k
	ang.pipSince = time.Now()
	ang.Unlock()
	log.Printf("angles: picture in picture %d -> %d (%s)", prev, k, why)
	kickScreen()
	pipApply()
}

// cameraFollowLocked points the broadcast at a player. Caller holds st.mu.
// One camera (or angles in manual mode): the program camera follows the
// player. Auto angles: a hard cut to an angle that is there already, or a
// free angle is sent there and the cut follows when it arrived.
func cameraFollowLocked(slot int, why string) {
	if !anglesAuto() {
		programExecLocked(fmt.Sprintf("follow %d", slot))
		return
	}
	snaps := snapAngles(true)
	prog := angleProgram()
	for _, s := range snaps {
		if s.K == prog && s.Slot == slot {
			return // already on air
		}
	}
	for _, s := range snaps {
		if s.K != prog && s.Ready && !s.Pending && s.Slot == slot {
			k := s.K
			goGuarded("angle-cut", func() { _ = angleSetProgram(k, why) })
			return
		}
	}
	ang.Lock()
	busy := ang.cutBusy
	pip := ang.pip
	ang.Unlock()
	free := -1
	for _, s := range snaps {
		if s.K != prog && s.K != pip && s.Ready && !s.Pending {
			free = s.K
			break
		}
	}
	if free < 0 || busy {
		programExecLocked(fmt.Sprintf("follow %d", slot))
		return
	}
	in := angleInst(free)
	if in == nil { // removed a moment ago (count changed in the panel)
		programExecLocked(fmt.Sprintf("follow %d", slot))
		return
	}
	if free == 1 {
		st.pipeExecLocked(fmt.Sprintf("follow %d", slot))
	} else {
		in.mu.Lock()
		in.pipeExecLocked(fmt.Sprintf("follow %d", slot))
		in.curTargetSlot, in.lastSwitch = slot, time.Now()
		in.mu.Unlock()
	}
	ang.Lock()
	ang.cutBusy, ang.cutTo = true, free
	ang.Unlock()
	goGuarded("angle-cut", func() {
		defer func() {
			ang.Lock()
			ang.cutBusy, ang.cutTo = false, 0
			ang.Unlock()
		}()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
			in.mu.Lock()
			there := in.followSlotLocked() == slot
			in.mu.Unlock()
			if there {
				time.Sleep(350 * time.Millisecond) // let the camera settle on its player
				_ = angleSetProgram(free, why)
				return
			}
		}
		log.Printf("angles: angle %d did not reach slot %d -- following on air instead", free, slot)
		st.mu.Lock()
		programExecLocked(fmt.Sprintf("follow %d", slot))
		st.mu.Unlock()
	})
}

// programExecLocked sends a console command to the angle on air. Caller holds st.mu.
func programExecLocked(line string) bool {
	k := angleProgram()
	if k == 1 || anglesCount() == 1 {
		return st.pipeExecLocked(line)
	}
	in := angleInst(k)
	if in == nil {
		return st.pipeExecLocked(line)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.pipeExecLocked(line)
}

// programFollowSlotLocked: the player the camera on air follows (-1 free
// cam, nil = unknown). Caller holds st.mu.
func programFollowSlotLocked() *int {
	k := angleProgram()
	if k == 1 || anglesCount() == 1 {
		return st.tele.FollowSlot
	}
	in := angleInst(k)
	if in == nil {
		return st.tele.FollowSlot
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.tele.FollowSlot
}

// programTele: the telemetry of the angle on air (overlay texts).
func programTele() Telemetry {
	k := angleProgram()
	in := st
	if k > 1 && anglesCount() > 1 {
		if a := angleInst(k); a != nil {
			in = a
		}
	}
	st.mu.Lock()
	server, target, targetSlot := st.tele.Server, st.curTarget, st.curTargetSlot
	st.mu.Unlock()
	in.mu.Lock() // never st.mu and an angle's mu in this order (see cameraFollowLocked)
	t := in.tele
	in.mu.Unlock()
	if t.Server == "" {
		t.Server = server
	}
	t.Following = followingName(t, in == st, target, targetSlot)
	return t
}

// followingName is the player a camera shows, as a name (overlay text). The
// client's "following" is what "follow" was given -- often a slot number --
// and it is not cleared when the camera goes to free cam; the engine's own
// following_slot is the truth when the client reports it.
func followingName(t Telemetry, live bool, target string, targetSlot int) string {
	slot := -2 // unknown (old client)
	if t.FollowSlot != nil {
		slot = *t.FollowSlot
		if slot < 0 {
			return "" // free cam
		}
	} else if n, err := strconv.Atoi(strings.TrimSpace(t.Following)); err == nil {
		slot = n
	} else {
		return t.Following // already a name
	}
	ang.Lock()
	name := ang.names[slot]
	ang.Unlock()
	switch {
	case name != "":
		return name
	case live && target != "" && (slot == targetSlot || t.FollowSlot == nil):
		return target // one camera: the director's own pick
	case t.FollowSlot != nil && strings.TrimSpace(t.Following) != strconv.Itoa(slot) && t.Following != "":
		return t.Following // a name the client reported for this slot
	}
	return ""
}

/* ------------------------------ the angle loop ----------------------------- */

func setupAngles() {
	loadAngles()
	c := anglesCfg()
	if c.Count > 1 {
		ok, why := anglesSupported()
		if ok {
			log.Printf("angles: %d cameras on the same server (auto %v, picture in picture %v)", c.Count, c.Auto, c.Pip)
		} else {
			log.Printf("angles: %d set in angles.json but off: %s", c.Count, why)
		}
	}
	goGuarded("angles", angleLoop)
}

/* angleGuard: a server that drops the live camera right after an angle joins
 * (a mod refusing a second client of this PC -- duplicate GUID/NGUID, IP
 * limit, ...) would otherwise kick the live camera every minute for hours:
 * redeploy -> angle joins -> live kicked -> redeploy. After two such drops in a
 * row the angles stay off on that server for angleBlockFor. */
const (
	angleKickWindow = 45 * time.Second
	angleBlockFor   = 6 * time.Hour
)

type angleGuardT struct {
	sync.Mutex
	server      string
	lastStart   time.Time // an angle started on server
	strikes     int
	blocked     map[string]time.Time // server -> until
	ipBlocked   map[string]time.Time // "server#k" -> until: angle k refused by a per-IP limit
	liveActive  bool
	activeSince time.Time
}

var angleGuard = angleGuardT{blocked: map[string]time.Time{}, ipBlocked: map[string]time.Time{}}

// ipLimitRefusal: a server refused a client because this PC's IP already has
// as many connections as the mod allows. Texts:
//   - "Too many connections from your IP." -- ETPub/etmod/ETrun/silEnT
//     ClientConnect, g_maxConnsPerIP (etmod src/game/g_client.c L2650ff,
//     etpub src/game/g_client.c L2400-2414; ETrun default 3,
//     docs/server_cvars.md);
//   - "Only %d connection%s per IP %s allowed on this server!" -- N!tmod
//     IsFakepConnection, ip_max_clients (<= 0 counts as 3; N!tmod 2.3.5
//     qagame IsFakepConnection), and NoQuarter (trunk/src/game/g_client.c
//     L2041-2150).
//
// Pure (tested).
func ipLimitRefusal(reason string) bool {
	r := strings.ToLower(cleanName(reason))
	return strings.Contains(r, "too many connections from your ip") ||
		strings.Contains(r, "per ip") && strings.Contains(r, "allowed on this server")
}

// blockAngleIP keeps angle k off server for angleBlockFor after a per-IP
// refusal. It returns the alert text the first time (empty while blocked).
func (g *angleGuardT) blockAngleIP(server string, k int, now time.Time) string {
	g.Lock()
	defer g.Unlock()
	key := fmt.Sprintf("%s#%d", server, k)
	if until, ok := g.ipBlocked[key]; ok && now.Before(until) {
		return ""
	}
	g.ipBlocked[key] = now.Add(angleBlockFor)
	return fmt.Sprintf("camera angle %d was refused by %s: too many connections from this PC's IP -- "+
		"angle %d stays off on that server for %v (N!tmod and ETrun allow 3 per IP by default: live + 2 angles)",
		k, server, k, angleBlockFor)
}

// angleIPBlocked: angle k is kept off server by blockAngleIP.
func angleIPBlocked(server string, k int, now time.Time) bool {
	angleGuard.Lock()
	defer angleGuard.Unlock()
	key := fmt.Sprintf("%s#%d", server, k)
	until, ok := angleGuard.ipBlocked[key]
	if ok && !now.Before(until) {
		delete(angleGuard.ipBlocked, key)
		return false
	}
	return ok
}

func (g *angleGuardT) blockedLocked(server string, now time.Time) bool {
	until, ok := g.blocked[server]
	if ok && now.After(until) {
		delete(g.blocked, server)
		return false
	}
	return ok
}

// observe is fed the live camera's state every loop. It returns a message
// when the server was just blocked. Pure apart from the guard (tested).
func (g *angleGuardT) observe(server, state string, anglesOn, angleUp bool, now time.Time) string {
	g.Lock()
	defer g.Unlock()
	active := state == "active"
	switch {
	case active && !g.liveActive:
		g.activeSince = now
	case active && anglesOn && g.server == server && g.strikes > 0 &&
		now.Sub(g.activeSince) > 3*time.Minute && now.Sub(g.lastStart) > 3*time.Minute:
		g.strikes = 0 // live and angles get along on this server
	}
	dropped := g.liveActive && state == "disconnected"
	g.liveActive = active
	// a server restart drops every camera; a server refusing the second
	// camera drops the live one while the angle stays
	if !dropped || !angleUp || server == "" || g.server != server || g.lastStart.IsZero() ||
		now.Sub(g.lastStart) > angleKickWindow {
		return ""
	}
	g.strikes++
	if g.strikes < 2 {
		return ""
	}
	g.strikes = 0
	g.blocked[server] = now.Add(angleBlockFor)
	return fmt.Sprintf("the live camera was dropped right after a camera angle joined %s, twice -- "+
		"angles stay off on that server for %v (the server or its mod refuses a second client of this PC)",
		server, angleBlockFor)
}

func (g *angleGuardT) started(server string, now time.Time) {
	g.Lock()
	if g.server != server {
		g.strikes = 0
	}
	g.server, g.lastStart = server, now
	g.Unlock()
}

// angleBackoff: the wait before an angle starts again after n drops right
// after joining (15 s, 30 s, 1 min, ... at most 10 min). Pure (tested).
func angleBackoff(n int) time.Duration {
	d := 15 * time.Second
	for i := 0; i < n && d < 10*time.Minute; i++ {
		d *= 2
	}
	if d > 10*time.Minute {
		d = 10 * time.Minute
	}
	return d
}

func angleServerBlocked(server string) bool {
	angleGuard.Lock()
	defer angleGuard.Unlock()
	return angleGuard.blockedLocked(server, time.Now())
}

func angleLoop() {
	var lastPrep time.Time
	for {
		hb.beat("angles")
		time.Sleep(2 * time.Second)
		n := anglesCount()
		resizeAngles(n)

		st.mu.Lock()
		server, pw, liveState := st.currentServer, st.password, st.tele.State
		want := n > 1 && st.desired && st.runningLocked() && server != "" && liveState == "active"
		st.mu.Unlock()
		angleUp := false
		for _, a := range angleInstances() {
			a.mu.Lock()
			if a.pipeUp && a.tele.State == "active" {
				angleUp = true
			}
			a.mu.Unlock()
		}
		if msg := angleGuard.observe(server, liveState, n > 1, angleUp, time.Now()); msg != "" {
			log.Println("angles: " + msg)
			alertEvent("angles-blocked", msg)
		}
		if want && angleServerBlocked(server) {
			want = false
		}

		cells := angleCellsNow()
		placeWindow := !obsOn() && screenSupported
		for i, in := range angleInstances() {
			k := i + 2
			want := want && !angleIPBlocked(server, k, time.Now())
			in.mu.Lock()
			running := in.runningLocked()
			switch {
			case !want && running && in.adopted && (time.Since(in.startedAt) < 30*time.Second || lateAdopting.Load()):
				// taken over at agent start: the live camera reports "active"
				// only once its own pipe is back -- do not kill the angle meanwhile
			case !want:
				if running {
					log.Printf("angles: stopping angle %d", k)
					in.desired = false
					in.kill()
				}
			case running && in.adopted && in.currentServer == "" && time.Since(in.startedAt) < 20*time.Second:
				// taken over: its server comes with the first status line
			case running && in.currentServer != server:
				log.Printf("angles: angle %d -> new server %s", k, server)
				in.kill()
			case !running:
				if in.angleServer != server {
					in.angleFails, in.angleServer = 0, server
				}
				if time.Since(in.startedAt) < angleBackoff(in.angleFails) {
					break // back off a crashing or refused angle
				}
				at := image.Point{}
				if k-1 < len(cells) {
					at = cells[k-1]
				}
				// file work (links, key check) without the angle's lock: the
				// director reads every angle under st.mu and must not wait on a disk
				in.mu.Unlock()
				if err := prepareAngleHome(k); err != nil {
					log.Printf("angles: angle %d homepath: %v", k, err)
				}
				in.mu.Lock()
				if in.runningLocked() {
					break
				}
				args := buildAngleArgs(k, server, pw, at, placeWindow)
				in.pendingConnect = ""
				if pw != "" {
					in.pendingConnect = connectLine(server, pw)
				}
				in.pipeUp, in.pipeCaps, in.tele = false, nil, Telemetry{}
				in.specSent, in.activeSince = false, time.Time{}
				in.desired = true
				log.Printf("angles: starting angle %d on %s", k, server)
				if err := in.spawn(args); err != nil {
					log.Printf("angles: angle %d did not start: %v", k, err)
					in.startedAt = time.Now()
				} else {
					in.currentServer = server
					writeAnglePID(k, in.etCmd.Process.Pid)
					angleGuard.started(server, time.Now())
				}
			default:
				if in.tele.State == "active" && in.pipeUp {
					if in.activeSince.IsZero() {
						in.activeSince = time.Now()
					}
					if !in.specSent && time.Since(in.activeSince) > time.Duration(cfg.SpecDelaySec)*time.Second {
						for _, line := range specCommands() {
							in.pipeExecLocked(line)
						}
						for _, line := range cfg.PostConnectExec {
							in.pipeExecLocked(line)
						}
						in.specSent = true
						in.activeSince = time.Now()
						log.Printf("angles: angle %d is a spectator on %s", k, server)
					}
				} else {
					in.specSent, in.activeSince = false, time.Time{}
					// refused by a per-IP connection limit: retrying only
					// makes the server log "DoS" lines -- this angle stays off
					if in.tele.State == "disconnected" && ipLimitRefusal(in.tele.Reason) {
						if msg := angleGuard.blockAngleIP(server, k, time.Now()); msg != "" {
							log.Println("angles: " + msg)
							alertEvent("angles-blocked", msg)
						}
						in.desired = false
						in.freeSince = time.Time{}
						in.kill()
						break
					}
					// dropped by the server (kick, refused, map change gone wrong): start again
					if in.tele.State == "disconnected" {
						if in.freeSince.IsZero() {
							in.freeSince = time.Now()
						} else if time.Since(in.freeSince) > 20*time.Second {
							if time.Since(in.startedAt) < angleKickWindow+20*time.Second {
								in.angleFails++ // dropped right after joining: the server refuses it
							} else {
								in.angleFails = 0
							}
							log.Printf("angles: angle %d is not on the server -- restarting it (next try in %v)", k, angleBackoff(in.angleFails).Round(time.Second))
							in.freeSince = time.Time{}
							in.kill()
							in.startedAt = time.Now() // the back-off counts from here
						}
						break
					}
				}
				if in.tele.State != "disconnected" {
					in.freeSince = time.Time{}
				}
			}
			in.mu.Unlock()
		}

		// nothing on air that is not there
		prog, pip, _, c := angleView()
		snaps := snapAngles(false)
		ready := func(k int) bool {
			for _, s := range snaps {
				if s.K == k {
					return s.Ready || (k == 1 && s.Running)
				}
			}
			return false
		}
		if prog > 1 && !ready(prog) {
			_ = angleSetProgram(1, fmt.Sprintf("angle %d is not on the server", prog))
		}
		if pip > 0 && !ready(pip) {
			angleSetPip(0, fmt.Sprintf("angle %d is not on the server", pip))
		}
		ang.Lock()
		dirty := ang.sceneDirty
		ang.Unlock()
		if dirty && want && obsOn() && !replay.onAir() {
			if err := setScene(angleScene(prog)); err == nil {
				ang.Lock()
				ang.sceneDirty = false
				ang.Unlock()
				log.Printf("angles: OBS scene %s set (retry)", angleScene(prog))
			}
		}
		if n > 1 && c.Auto && time.Since(lastPrep) >= 3*time.Second {
			lastPrep = time.Now()
			prepAngles(c)
		}
	}
}

// resizeAngles creates or removes angle instances to match n.
func resizeAngles(n int) {
	ang.Lock()
	var drop []*instance
	for len(ang.insts) < n-1 {
		k := len(ang.insts) + 2
		in := &instance{name: fmt.Sprintf("angle%d", k), pipeAddr: anglePipeAddr(k), homepath: angleHomepath(k),
			stopPipe: make(chan struct{}), curTargetSlot: -1}
		// an angle ET from before an agent restart keeps running and is taken
		// over (killing it would leave its etkey on the server for a while,
		// and the new angle would be refused as a duplicate)
		if pid := pipeOwnerPID(in.pipeAddr); pid > 0 {
			if anglePIDOwnHome(k, pid) {
				in.adopted, in.desired, in.startedAt = true, true, time.Now()
				log.Printf("angles: angle %d still running (pid %d) -- taken over", k, pid)
			} else {
				// started by an agent before v1.12.2 from the shared live
				// homepath: same mod key as the live camera (silEnT/N!tmod
				// kick one of them) -- restart it with its own homepath
				log.Printf("angles: angle %d (pid %d) shares the live homepath -- restarting it with its own", k, pid)
				killPipeOwner(in.pipeAddr, in.name)
			}
		}
		ang.insts = append(ang.insts, in)
		goGuarded("pipeline-"+in.name, in.pipeLoop)
	}
	for len(ang.insts) > n-1 && len(ang.insts) > 0 {
		last := ang.insts[len(ang.insts)-1]
		ang.insts = ang.insts[:len(ang.insts)-1]
		drop = append(drop, last)
	}
	// an angle on air or shown small that is being removed: cut away from it
	// the normal way (OBS scene, picture in picture), before its ET goes
	cutAway := ang.program > n
	pipAway := ang.pip > n
	ang.Unlock()
	if cutAway {
		if err := angleSetProgram(1, "angle removed"); err != nil {
			ang.Lock()
			ang.program = 1
			ang.Unlock()
		}
	}
	if pipAway {
		angleSetPip(0, "angle removed")
	}
	for _, in := range drop {
		in.mu.Lock()
		if in.runningLocked() {
			log.Printf("angles: %s removed", in.name)
			in.desired = false
			in.kill()
		}
		in.mu.Unlock()
		close(in.stopPipe)
	}
}

// prepAngles keeps the angles that are off air on the hottest players the
// program angle is not on, and handles the automatic picture in picture.
func prepAngles(c anglesConfig) {
	players, reliable, ok := queryPlayersSlots(pipeTimeout())
	if !ok || !reliable {
		return // slots_reliable false: a "follow <slot>" may hit the wrong player
	}
	dc := dcfg.get()
	heat := feed.heatBySlot(time.Now().UnixMilli(), dc.HeatWindowSec, dc.HeatHalfLifeSec)
	st.mu.Lock()
	locked := st.speclockSeen
	st.mu.Unlock()
	cands := followCandidates(players, cfg.WatchName, locked)
	names := map[int]string{}
	for _, p := range players {
		names[p.Slot] = cleanName(p.Name)
	}
	ang.Lock()
	ang.names = names
	ang.Unlock()
	if len(cands) == 0 {
		return
	}
	// hottest first; on equal heat a human before a bot
	sort.SliceStable(cands, func(i, j int) bool {
		if hi, hj := heat[cands[i].Slot], heat[cands[j].Slot]; hi != hj {
			return hi > hj
		}
		return !cands[i].Bot && cands[j].Bot
	})
	prog, pip, _, _ := angleView()
	snaps := snapAngles(false)
	covered := map[int]bool{}
	for _, s := range snaps {
		if s.K == prog && s.Slot >= 0 {
			covered[s.Slot] = true
		}
	}
	ang.Lock()
	hold := time.Now().Before(ang.manualUntil)
	cutTo := ang.cutTo
	ang.Unlock()
	for _, s := range snaps {
		if s.K == prog || !s.Ready || s.Pending || (hold && s.K == pip) || s.K == cutTo {
			if s.Pending {
				covered[s.Target] = true
			} else if s.Slot >= 0 {
				covered[s.Slot] = true
			}
			continue
		}
		in := angleInst(s.K)
		if in == nil {
			continue
		}
		in.mu.Lock()
		recent := time.Since(in.lastSwitch) < 20*time.Second
		in.mu.Unlock()
		dup := s.Slot < 0 || covered[s.Slot]
		best := -1
		for _, p := range cands {
			if !covered[p.Slot] {
				best = p.Slot
				break
			}
		}
		better := best >= 0 && s.Slot != best && heat[best] > heat[s.Slot]*1.5+0.3
		if best >= 0 && (dup || (better && !recent)) {
			in.mu.Lock()
			in.pipeExecLocked(fmt.Sprintf("follow %d", best))
			in.curTargetSlot, in.lastSwitch = best, time.Now()
			in.mu.Unlock()
			covered[best] = true
			continue
		}
		if s.Slot >= 0 {
			covered[s.Slot] = true
		}
	}

	// automatic picture in picture: a second player is hot too
	if !c.Pip || !c.PipAuto || hold {
		return
	}
	progSlot := -1
	for _, s := range snaps {
		if s.K == prog {
			progSlot = s.Slot
		}
	}
	bestK, bestHeat := 0, 0.0
	for _, s := range snaps {
		if s.K == prog || !s.Ready || s.Slot < 0 || s.Slot == progSlot {
			continue
		}
		if h := heat[s.Slot]; h > bestHeat {
			bestK, bestHeat = s.K, h
		}
	}
	ang.Lock()
	since := time.Since(ang.pipSince)
	ang.Unlock()
	switch {
	case pip == 0 && bestK > 0 && bestHeat >= pipShowHeat:
		angleSetPip(bestK, fmt.Sprintf("second hot player (heat %.1f)", bestHeat))
	case pip > 0 && since > pipMinShow && (bestK == 0 || bestHeat < pipHideHeat):
		angleSetPip(0, "cooled down")
	case pip > 0 && bestK > 0 && bestK != pip && since > pipMinShow:
		angleSetPip(bestK, "hotter second player")
	}
}

const (
	pipShowHeat = 1.2
	pipHideHeat = 0.5
	pipMinShow  = 8 * time.Second
)

/* ------------------------------ HTTP endpoints ----------------------------- */

// anglesBrief for /status (no instance locks: it runs under st.mu).
func anglesBrief() map[string]any {
	prog, pip, n, c := angleView()
	return map[string]any{"count": n, "program": prog, "pip": pip, "auto": c.Auto && n > 1}
}

func anglesStatus() map[string]any {
	ok, why := anglesSupported()
	c := anglesCfg()
	prog, pip, n, _ := angleView()
	ang.Lock()
	manual := time.Now().Before(ang.manualUntil)
	lastErr := ang.lastErr
	pos := map[int]image.Point{}
	for k, p := range ang.pos {
		pos[k] = p
	}
	ang.Unlock()
	var list []map[string]any
	for _, s := range snapAngles(false) {
		m := map[string]any{"angle": s.K, "title": angleTitle(s.K), "running": s.Running, "ready": s.Ready,
			"state": s.State, "following": s.Following, "following_slot": s.Slot, "map": s.Map,
			"on_air": s.K == prog, "pip": s.K == pip}
		if obsOn() {
			m["scene"] = angleScene(s.K)
		} else if p, has := pos[s.K]; has {
			m["x"], m["y"] = p.X, p.Y
		}
		list = append(list, m)
	}
	out := map[string]any{"config": c, "count": n, "program": prog, "pip": pip, "supported": ok,
		"angles": list, "manual_hold": manual, "obs": obsOn()}
	if !ok {
		out["note"] = why
	}
	st.mu.Lock()
	cur := st.currentServer
	st.mu.Unlock()
	if cur != "" && n > 1 && angleServerBlocked(cur) {
		out["note"] = "angles are off on " + cur + ": it dropped the live camera when an angle joined"
	}
	if lastErr != "" {
		out["error"] = lastErr
	}
	return out
}

// GET /angles -> status; POST /angles {"program":k} | {"pip":k} | {"angle":k,"slot":n}
func handleAngles(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 200, anglesStatus())
		return
	}
	var req struct {
		Program *int `json:"program"`
		Pip     *int `json:"pip"`
		Angle   *int `json:"angle"`
		Slot    *int `json:"slot"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": `body: {"program":k} | {"pip":k} | {"angle":k,"slot":n}`})
		return
	}
	n := anglesCount()
	hold := func() {
		ang.Lock()
		ang.manualUntil = time.Now().Add(time.Duration(cfg.DirMinSec) * time.Second)
		ang.Unlock()
		st.mu.Lock()
		st.nextSwitch = time.Now().Add(time.Duration(cfg.DirMinSec) * time.Second)
		st.manualUntil = st.nextSwitch
		st.mu.Unlock()
	}
	switch {
	case req.Program != nil:
		k := *req.Program
		if k < 1 || k > n {
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("angle 1..%d", n)})
			return
		}
		if in := angleInst(k); k > 1 && in != nil {
			in.mu.Lock()
			rd := in.angleReadyLocked()
			in.mu.Unlock()
			if !rd {
				writeJSON(w, 409, map[string]string{"error": fmt.Sprintf("angle %d is not on the server yet", k)})
				return
			}
		}
		hold()
		if err := angleSetProgram(k, "panel"); err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
	case req.Pip != nil:
		k := *req.Pip
		if !obsOn() && !screenSupported {
			writeJSON(w, 409, map[string]string{"error": "picture in picture needs OBS or the agent's own stream on Linux"})
			return
		}
		if k < 0 || k > n {
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("angle 0..%d", n)})
			return
		}
		if !anglesCfg().Pip && k > 0 {
			writeJSON(w, 409, map[string]string{"error": "picture in picture is switched off"})
			return
		}
		hold()
		angleSetPip(k, "panel")
	case req.Angle != nil && req.Slot != nil:
		k := *req.Angle
		in := angleInst(k)
		if k < 1 || k > n || in == nil {
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("angle 1..%d", n)})
			return
		}
		hold()
		in.mu.Lock()
		ok := in.pipeExecLocked(fmt.Sprintf("follow %d", *req.Slot))
		in.curTargetSlot, in.lastSwitch = *req.Slot, time.Now()
		in.mu.Unlock()
		if ok && k == angleProgram() {
			st.mu.Lock()
			st.curTargetSlot = *req.Slot
			st.mu.Unlock()
		}
		if !ok {
			writeJSON(w, 503, map[string]string{"error": "that angle's pipeline is not connected"})
			return
		}
		log.Printf("angles: angle %d follows slot %d (panel)", k, *req.Slot)
	default:
		writeJSON(w, 400, map[string]string{"error": `body: {"program":k} | {"pip":k} | {"angle":k,"slot":n}`})
		return
	}
	writeJSON(w, 200, anglesStatus())
}

// GET/POST /angles/config -> angles.json
func handleAnglesConfig(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method == http.MethodPost {
		c := anglesCfg()
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad json: " + err.Error()})
			return
		}
		c = c.normalized()
		if err := saveAngles(c); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		ang.Lock()
		old := ang.cfg
		ang.cfg = c
		if !c.Pip {
			ang.pip = 0
		}
		ang.Unlock()
		log.Printf("angles: settings saved (count %d, auto %v, pip %v %s %d%%)", c.Count, c.Auto, c.Pip, c.PipCorner, c.PipSize)
		pipOn := func(x anglesConfig) bool { return x.Pip && x.Count > 1 }
		if pipOn(old) != pipOn(c) || (pipOn(c) && (old.PipCorner != c.PipCorner || old.PipSize != c.PipSize)) {
			if ffmpegStreamOn() && !obsOn() {
				go ffmpegRestart() // the picture-in-picture input is part of the ffmpeg command
			}
		}
		kickScreen()
		obsPipKick() // OBS: corner, size or on/off of the pip scene item
	}
	writeJSON(w, 200, anglesStatus())
}

/* ------------------------------ angle homepaths ----------------------------- */

// writeAnglePID notes which ET runs from angle k's own homepath, so a later
// agent only takes over angles it knows are not sharing the live homepath.
func writeAnglePID(k, pid int) {
	_ = os.WriteFile(filepath.Join(angleHomepath(k), ".wtv-pid"), []byte(strconv.Itoa(pid)+"\n"), 0o644)
}

// anglePIDOwnHome: the ET with pid was started from angle k's own homepath.
func anglePIDOwnHome(k, pid int) bool {
	b, err := os.ReadFile(filepath.Join(angleHomepath(k), ".wtv-pid"))
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return err == nil && n == pid
}

// angleHomepath: angle k's own ET homepath next to config.json. Servers refuse
// a client whose etkey or mod key (both in the homepath) is already on the
// server, so the angles cannot share the live homepath like the replay ET.
func angleHomepath(k int) string {
	dir := agentDir()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs // ET runs in its own folder: a relative path would point there
	}
	return filepath.Join(dir, "angles", fmt.Sprintf("a%d", k))
}

// prepareAngleHome links every pk3 of the live homepath (mods, downloaded
// maps) into angle k's homepath, so the angle needs no download. Hard links
// (no copy, no admin rights on Windows), symbolic links across disks; links
// whose live file is gone are removed. The angle's own etkey and profile stay.
func prepareAngleHome(k int) error {
	dst := angleHomepath(k)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	src := cfg.LiveHomepath
	if src == "" {
		src = defaultEtHomepath()
	}
	if src == "" {
		return errStr("live_homepath unknown -- the angle downloads what the server offers")
	}
	err := linkPK3Tree(src, dst)
	others := []string{src}
	for j := 2; j < k; j++ {
		others = append(others, angleHomepath(j))
	}
	for _, f := range removeSharedKeys(dst, others) {
		log.Printf("angles: angle %d had a copy of %s's key file %s -- removed, the game makes its own", k, f.from, f.rel)
	}
	return err
}

type sharedKey struct{ rel, from string }

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ai, e1 := os.Stat(a)
	bi, e2 := os.Stat(b)
	return e1 == nil && e2 == nil && os.SameFile(ai, bi)
}

// isKeyFile: a file a game or mod keeps a player identity in (etkey, N!tmod
// nkey.dat, guid/key files of other mods). Pure (tested).
func isKeyFile(name string) bool {
	n := strings.ToLower(name)
	if n == "hunkusage.dat" || n == "servercache.dat" {
		return false // the game's own caches, the same on every install
	}
	return strings.Contains(n, "key") || strings.Contains(n, "guid") || strings.HasSuffix(n, ".dat")
}

// removeSharedKeys deletes key files in dst (top level and one folder deep)
// that are the same file or byte-identical to the one at the same place in
// any of others -- a copied homepath would give the angle the live camera's
// identity ("duplicate guid", "Duplicate NGUID"). Pure file work (tested).
func removeSharedKeys(dst string, others []string) []sharedKey {
	var out []sharedKey
	for _, o := range others {
		if sameDir(o, dst) {
			return nil // misconfigured: the angle's folder is the live one -- touch nothing
		}
	}
	var rels []string
	top, _ := os.ReadDir(dst)
	for _, e := range top {
		if !e.IsDir() {
			rels = append(rels, e.Name())
			continue
		}
		sub, _ := os.ReadDir(filepath.Join(dst, e.Name()))
		for _, f := range sub {
			if !f.IsDir() {
				rels = append(rels, filepath.Join(e.Name(), f.Name()))
			}
		}
	}
	for _, rel := range rels {
		if !isKeyFile(filepath.Base(rel)) || strings.EqualFold(filepath.Ext(rel), ".pk3") {
			continue
		}
		mine := filepath.Join(dst, rel)
		mi, err := os.Stat(mine)
		if err != nil || mi.Size() > 1<<20 {
			continue
		}
		for _, o := range others {
			theirs := filepath.Join(o, rel)
			ti, err := os.Stat(theirs)
			if err != nil || ti.Size() != mi.Size() {
				continue
			}
			same := os.SameFile(mi, ti)
			if !same {
				a, e1 := os.ReadFile(mine)
				b, e2 := os.ReadFile(theirs)
				same = e1 == nil && e2 == nil && bytes.Equal(a, b)
			}
			if same && os.Remove(mine) == nil {
				out = append(out, sharedKey{rel: rel, from: o})
				break
			}
		}
	}
	return out
}

// defaultEtHomepath: ET:Legacy's own homepath when et_args sets none
// (Windows: Documents\ETLegacy, also under OneDrive; Linux: ~/.etlegacy);
// "" if none of them exists.
func defaultEtHomepath() string {
	var cands []string
	if runtime.GOOS == "windows" {
		for _, base := range []string{os.Getenv("USERPROFILE"), filepath.Join(os.Getenv("USERPROFILE"), "OneDrive"), os.Getenv("OneDrive")} {
			if base != "" {
				cands = append(cands, filepath.Join(base, "Documents", "ETLegacy"))
			}
		}
	} else if h, err := os.UserHomeDir(); err == nil {
		cands = append(cands, filepath.Join(h, ".etlegacy"))
	}
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			return c
		}
	}
	return ""
}

// linkPK3Tree mirrors src/<dir>/*.pk3 into dst/<dir>/ (one level, like ET's
// mod folders). Pure file work (tested).
func linkPK3Tree(src, dst string) error {
	dirs, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	var firstErr error
	for _, d := range dirs {
		if !d.IsDir() || d.Name() == "profiles" || strings.HasPrefix(d.Name(), ".") {
			continue
		}
		files, err := os.ReadDir(filepath.Join(src, d.Name()))
		if err != nil {
			continue
		}
		want := map[string]bool{}
		for _, f := range files {
			if f.IsDir() || !strings.EqualFold(filepath.Ext(f.Name()), ".pk3") {
				continue
			}
			want[f.Name()] = true
			from := filepath.Join(src, d.Name(), f.Name())
			to := filepath.Join(dst, d.Name(), f.Name())
			fi, err := os.Stat(from)
			if err != nil {
				continue
			}
			if ti, err := os.Stat(to); err == nil && ti.Size() == fi.Size() {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(to), 0o755)
			_ = os.Remove(to)
			if err := os.Link(from, to); err != nil {
				if err2 := os.Symlink(from, to); err2 != nil && firstErr == nil {
					firstErr = fmt.Errorf("link %s: %v", f.Name(), err)
				}
			}
		}
		// a link whose live pk3 is gone (pk3 cleanup, map pack removed); the
		// list of what was linked tells links from the angle's own downloads
		list := filepath.Join(dst, d.Name(), ".wtv-linked")
		if old, err := os.ReadFile(list); err == nil {
			for _, n := range strings.Split(string(old), "\n") {
				if n != "" && !want[n] && filepath.Base(n) == n {
					_ = os.Remove(filepath.Join(dst, d.Name(), n))
				}
			}
		}
		if len(want) > 0 {
			var names []string
			for n := range want {
				names = append(names, n)
			}
			sort.Strings(names)
			_ = os.WriteFile(list, []byte(strings.Join(names, "\n")+"\n"), 0o644)
		} else {
			_ = os.Remove(list)
		}
	}
	return firstErr
}
