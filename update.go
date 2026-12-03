package main

// Self-update from the GitHub releases of this repository.
//
// update_mode "notify" (default) checks every update_check_hours and reports a
// newer release (log, /status, /update, alert); "auto" also installs it;
// "off" does nothing on its own. "update install" in the console or
// POST /update/install installs on demand.
//
// Installing is careful, in this order:
//  1. download SHA256SUMS and the binary for this OS (size-capped);
//  2. the binary's SHA-256 must match SHA256SUMS -- no checksum, no install;
//  3. the new binary must run and print exactly the release tag on --version;
//  4. swap: Linux renames over the running file (atomic); Windows renames the
//     running exe to <exe>.old (allowed while it runs) and the new one into
//     place, rolling back if the second rename fails;
//  5. re-exec like /restart: the live ET keeps running and is adopted.
//
// Dev builds (version "dev") are never updated automatically.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const updateRepo = "wolffileseu/WolfTV_Agent"

var (
	updateLatestURL = "https://api.github.com/repos/" + updateRepo + "/releases/latest"
	updateHTTP      = &http.Client{Timeout: 60 * time.Second}
	// updateExeFn is the binary an update replaces (tests point it elsewhere).
	updateExeFn = currentExe
	// updateVerifyFn runs the downloaded binary and returns its --version output.
	updateVerifyFn = verifyBinaryVersion
	// updateRestartFn hands over to the new binary (re-exec + exit).
	updateRestartFn = func(exe, tag string) error {
		if err := reexecAs(exe, "update to "+tag); err != nil {
			return err
		}
		goGuarded("update-exit", func() {
			time.Sleep(400 * time.Millisecond)
			if console != nil {
				console.flush(time.Second)
			}
			os.Exit(0)
		})
		return nil
	}
)

const maxUpdateBinary = 128 << 20

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
	// Digest is GitHub's "sha256:<hex>" of the asset (newer releases).
	Digest string `json:"digest"`
}

type releaseInfo struct {
	Tag     string         `json:"tag_name"`
	HTMLURL string         `json:"html_url"`
	Assets  []releaseAsset `json:"assets"`
}

func (r *releaseInfo) asset(name string) *releaseAsset {
	for i := range r.Assets {
		if r.Assets[i].Name == name {
			return &r.Assets[i]
		}
	}
	return nil
}

// updateState is what /update and /status report.
type updateState struct {
	mu         sync.Mutex
	latest     *releaseInfo
	checkedAt  time.Time
	lastErr    string
	installing bool
	notified   string // newest tag already announced
}

var upd = &updateState{}

func assetNameFor(goos string) string {
	if goos == "windows" {
		return "wolftv-agent.exe"
	}
	return "wolftv-agent"
}

// parseVersion reads "v1.2.3" (or "1.2.3"); ok=false for "dev" or junk.
func parseVersion(v string) (out [3]int, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	p := strings.Split(v, ".")
	if len(p) != 3 {
		return out, false
	}
	for i := range p {
		n, err := strconv.Atoi(p[i])
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// newerVersion reports whether latest is a newer release than cur. A dev or
// unparsable current version is never "older" (no auto-update of dev builds).
func newerVersion(cur, latest string) bool {
	c, ok1 := parseVersion(cur)
	l, ok2 := parseVersion(latest)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < 3; i++ {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

// checkForUpdate asks GitHub for the latest release and records it.
func checkForUpdate(ctx context.Context) (*releaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", updateLatestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "wolftv-agent/"+version)
	resp, err := updateHTTP.Do(req)
	var rel releaseInfo
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			err = fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
		} else if derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); derr != nil {
			err = fmt.Errorf("release info: %v", derr)
		} else if rel.Tag == "" {
			err = errors.New("release info without tag")
		}
	}
	upd.mu.Lock()
	upd.checkedAt = time.Now()
	if err != nil {
		upd.lastErr = err.Error()
	} else {
		upd.lastErr = ""
		upd.latest = &rel
	}
	upd.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &rel, nil
}

// updateStatus is the JSON for /update and /status.
func updateStatus() map[string]any {
	upd.mu.Lock()
	defer upd.mu.Unlock()
	m := map[string]any{
		"current":    version,
		"mode":       cfg.UpdateMode,
		"installing": upd.installing,
		"available":  false,
	}
	if !upd.checkedAt.IsZero() {
		m["checked_at"] = upd.checkedAt.Format(time.RFC3339)
	}
	if upd.lastErr != "" {
		m["error"] = upd.lastErr
	}
	if upd.latest != nil {
		m["latest"] = upd.latest.Tag
		m["url"] = upd.latest.HTMLURL
		m["available"] = newerVersion(version, upd.latest.Tag)
	}
	return m
}

// parseSums reads a sha256sum file: "<hex>  <name>" (or "<hex> *<name>").
func parseSums(r io.Reader) map[string]string {
	sums := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 || len(f[0]) != 64 {
			continue
		}
		if _, err := hex.DecodeString(f[0]); err != nil {
			continue
		}
		sums[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
	}
	return sums
}

func download(ctx context.Context, url string, w io.Writer, limit int64) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "wolftv-agent/"+version)
	resp, err := updateHTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("download %s: HTTP %d", filepath.Base(url), resp.StatusCode)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("download %s: larger than %d bytes", filepath.Base(url), limit)
	}
	return n, err
}

// verifyBinaryVersion runs "<exe> --version" (bounded) and returns the output.
func verifyBinaryVersion(exe string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// currentExe is the path of the running binary (symlinks resolved).
func currentExe() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe, nil
}

var errUpdateBusy = errors.New("an update is already being installed")

// installUpdate downloads, verifies and installs rel over exe, then restarts.
// If rel is nil the latest release is fetched first.
func installUpdate(ctx context.Context, rel *releaseInfo, exe string) (string, error) {
	upd.mu.Lock()
	if upd.installing {
		upd.mu.Unlock()
		return "", errUpdateBusy
	}
	upd.installing = true
	upd.mu.Unlock()
	defer func() {
		upd.mu.Lock()
		upd.installing = false
		upd.mu.Unlock()
	}()

	if rp != nil && replay.isActive() {
		return "", errors.New("a replay is in flight; retry once it finishes")
	}
	if rel == nil {
		var err error
		if rel, err = checkForUpdate(ctx); err != nil {
			return "", err
		}
	}
	if !newerVersion(version, rel.Tag) {
		return "", fmt.Errorf("no newer release (running %s, latest %s)", version, rel.Tag)
	}
	name := assetNameFor(runtime.GOOS)
	bin, sumsAsset := rel.asset(name), rel.asset("SHA256SUMS")
	if bin == nil {
		return "", fmt.Errorf("release %s has no %s", rel.Tag, name)
	}
	if sumsAsset == nil {
		return "", fmt.Errorf("release %s has no SHA256SUMS -- refusing to install an unverified binary", rel.Tag)
	}

	var sumsBuf strings.Builder
	if _, err := download(ctx, sumsAsset.URL, &sumsBuf, 64<<10); err != nil {
		return "", err
	}
	want := parseSums(strings.NewReader(sumsBuf.String()))[name]
	if want == "" {
		return "", fmt.Errorf("SHA256SUMS of %s lists no %s", rel.Tag, name)
	}

	newPath := exe + ".new"
	_ = os.Remove(newPath)
	f, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, derr := download(ctx, bin.URL, io.MultiWriter(f, h), maxUpdateBinary)
	cerr := f.Close()
	cleanup := func() { _ = os.Remove(newPath) }
	if derr != nil || cerr != nil {
		cleanup()
		return "", errors.Join(derr, cerr)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		cleanup()
		return "", fmt.Errorf("checksum mismatch for %s (got %s, want %s) -- not installed", name, got[:12], want[:12])
	}
	if out, err := updateVerifyFn(newPath); err != nil || out != rel.Tag {
		cleanup()
		return "", fmt.Errorf("new binary failed its self-test (--version = %q, err %v) -- not installed", out, err)
	}

	if err := swapBinary(exe, newPath); err != nil {
		cleanup()
		return "", err
	}
	log.Printf("update: %s installed (was %s, checksum ok) -- restarting; ET keeps running", rel.Tag, version)
	alertEvent("update-installed", fmt.Sprintf("updated %s → %s, restarting (ET keeps running)", version, rel.Tag))
	if err := updateRestartFn(exe, rel.Tag); err != nil {
		return rel.Tag, fmt.Errorf("installed, but restart failed (restart the agent by hand): %v", err)
	}
	return rel.Tag, nil
}

// swapBinary puts newPath in place of exe.
func swapBinary(exe, newPath string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(newPath, exe) // atomic; the running process keeps its inode
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("move running exe aside: %v", err)
	}
	if err := os.Rename(newPath, exe); err != nil {
		if rerr := os.Rename(old, exe); rerr != nil {
			return fmt.Errorf("install failed (%v) AND rollback failed (%v): the old exe is %s", err, rerr, old)
		}
		return fmt.Errorf("install new exe: %v (rolled back)", err)
	}
	return nil
}

// cleanupOldBinary removes <exe>.old left by a Windows update (the previous
// process may still be exiting, so retry for a while).
func cleanupOldBinary() {
	exe, err := currentExe()
	if err != nil {
		return
	}
	old := exe + ".old"
	for i := 0; i < 12; i++ {
		if err := os.Remove(old); err == nil || os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Second)
	}
}

// updateCheckCycle is one periodic check: announce a new release once, and
// install it in auto mode.
func updateCheckCycle(ctx context.Context) {
	if cfg.UpdateMode == "off" {
		return
	}
	rel, err := checkForUpdate(ctx)
	if err != nil {
		log.Printf("update: check failed: %v", err)
		return
	}
	if !newerVersion(version, rel.Tag) {
		return
	}
	upd.mu.Lock()
	first := upd.notified != rel.Tag
	upd.notified = rel.Tag
	upd.mu.Unlock()
	if first {
		log.Printf("update: %s is available (running %s) -- %s", rel.Tag, version, rel.HTMLURL)
		if cfg.UpdateMode != "auto" {
			alertEvent("update-available", fmt.Sprintf("update %s available (running %s) — type `update install` or use the panel", rel.Tag, version))
		}
	}
	if cfg.UpdateMode == "auto" {
		exe, err := updateExeFn()
		if err == nil {
			_, err = installUpdate(ctx, rel, exe)
		}
		if err != nil {
			log.Printf("update: auto-install of %s failed: %v", rel.Tag, err)
			alertEvent("update-failed", fmt.Sprintf("auto-update to %s failed: %v", rel.Tag, err))
		}
	}
}

// updateLoop checks 2 minutes after start, then every update_check_hours.
func updateLoop() {
	time.Sleep(2 * time.Minute)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		updateCheckCycle(ctx)
		cancel()
		time.Sleep(time.Duration(cfg.UpdateCheckHours) * time.Hour)
	}
}

/* --------------------------------- HTTP ---------------------------------- */

// GET /update -> current/latest version (cached; ?check=1 asks GitHub now).
func handleUpdate(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.URL.Query().Get("check") == "1" {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		_, err := checkForUpdate(ctx)
		cancel()
		if err != nil {
			m := updateStatus()
			m["error"] = err.Error()
			writeJSON(w, 502, m)
			return
		}
	}
	writeJSON(w, 200, updateStatus())
}

// POST /update/install -> download, verify, swap, restart.
func handleUpdateInstall(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "POST only"})
		return
	}
	exe, err := updateExeFn()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	tag, err := installUpdate(ctx, nil, exe)
	if err != nil {
		code := 500
		if errors.Is(err, errUpdateBusy) {
			code = 409
		}
		log.Printf("update: install failed: %v", err)
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "installed": tag})
}
