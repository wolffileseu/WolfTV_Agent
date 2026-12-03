package main

/* ------------------------------ backup / restore ------------------------------
 *
 * The panel saves and restores the agent's settings together with its own
 * database (System -> Backup):
 *
 *   GET  /backup                  tar.gz of the settings files next to config.json
 *   POST /backup/restore[?config=0]  body: such a tar.gz; writes the files back
 *                                 and restarts the agent (ET keeps running)
 *
 * Only the files in backupFiles are saved or restored -- never logs, demos,
 * crash dumps or the runtime state. The archive holds secrets (agent token,
 * OBS password, Twitch tokens, stream key): the panel shows it to admins only.
 *
 * On restore the agent keeps its own "token" and "listen" in config.json, so
 * the panel that sends the backup can still reach it (a new install has a new
 * token). The files it replaces are saved first as
 * backup-before-restore-<time>.tar.gz next to config.json.
 */

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type backupFile struct {
	name   string // name in the archive and next to config.json
	secret bool   // written 0600
	json   bool   // must parse as JSON
}

var backupFiles = []backupFile{
	{"config.json", true, true},
	{"director.json", false, true},
	{"chat.json", false, true},
	{"stream.json", false, true},
	{"stream-target.json", true, true},
	{"twitch-auth.json", true, true},
	{"clips.json", false, true},
	{"angles.json", false, true},
	{"logo.png", false, false},
	{"standby.png", false, false},
	{"font.ttf", false, false},
}

const (
	backupMaxFile  = 16 << 20 // one file
	backupMaxTotal = 40 << 20 // whole archive, unpacked
	backupManifest = "wolftv-agent-backup.json"
)

func backupLookup(name string) (backupFile, bool) {
	for _, f := range backupFiles {
		if f.name == name {
			return f, true
		}
	}
	return backupFile{}, false
}

// backupPath: where a backup file lives on disk (config.json = configPath).
func backupPath(name string) string {
	if name == "config.json" {
		return configPath
	}
	return filepath.Join(agentDir(), name)
}

// writeBackupArchive packs the files that exist into a tar.gz.
func writeBackupArchive(w io.Writer, names []string) ([]string, error) {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	now := time.Now()
	var done []string
	add := func(name string, data []byte, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: now, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	for _, n := range names {
		f, _ := backupLookup(n)
		data, err := os.ReadFile(backupPath(n))
		if err != nil {
			continue // not there (yet): nothing to save
		}
		mode := int64(0644)
		if f.secret {
			mode = 0600
		}
		if err := add(n, data, mode); err != nil {
			return nil, err
		}
		done = append(done, n)
	}
	man, _ := json.MarshalIndent(map[string]any{
		"kind": "wolftv-agent-backup", "agent": version, "created": now.UTC().Format(time.RFC3339),
		"host": hostnameOr(""), "files": done,
	}, "", "  ")
	if err := add(backupManifest, append(man, '\n'), 0644); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return done, gz.Close()
}

func hostnameOr(d string) string {
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return d
}

func allBackupNames() []string {
	var n []string
	for _, f := range backupFiles {
		n = append(n, f.name)
	}
	return n
}

// readBackupArchive unpacks and checks a backup. Unknown entries are skipped
// (reported in skipped); a file that is too big, a JSON file that does not
// parse or a config.json without a valid token fails the whole restore.
func readBackupArchive(r io.Reader) (files map[string][]byte, skipped []string, err error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, fmt.Errorf("not a gzip archive: %w", err)
	}
	tr := tar.NewReader(gz)
	files = map[string][]byte{}
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("broken archive: %w", err)
		}
		name := h.Name
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			skipped = append(skipped, name)
			continue
		}
		if name == backupManifest {
			continue
		}
		f, ok := backupLookup(name)
		if !ok {
			skipped = append(skipped, name)
			continue
		}
		if h.Size > backupMaxFile {
			return nil, nil, fmt.Errorf("%s is too big", name)
		}
		total += h.Size
		if total > backupMaxTotal {
			return nil, nil, fmt.Errorf("archive is too big")
		}
		data, err := io.ReadAll(io.LimitReader(tr, backupMaxFile+1))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		if f.json && !json.Valid(data) {
			return nil, nil, fmt.Errorf("%s is not valid JSON", name)
		}
		files[name] = data
	}
	if c, ok := files["config.json"]; ok {
		if _, err := parseConfigBytes(c, false); err != nil {
			return nil, nil, fmt.Errorf("config.json: %v", err)
		}
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("no agent settings in the archive")
	}
	return files, skipped, nil
}

// setJSONKeys replaces top-level string values of a JSON object, keeping the
// key order (and adding keys that are missing). Pure (tested).
func setJSONKeys(raw []byte, set map[string]any) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	t, err := dec.Token()
	if err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object")
	}
	type kv struct {
		k string
		v json.RawMessage
	}
	var pairs []kv
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if nv, ok := set[k]; ok {
			v, _ = json.Marshal(nv)
		}
		seen[k] = true
		pairs = append(pairs, kv{k, v})
	}
	var extra []string
	for k := range set {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		v, _ := json.Marshal(set[k])
		pairs = append(pairs, kv{k, v})
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(p.k)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(p.v)
	}
	b.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, b.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// restoreMachineKeys stay as they are on THIS machine when a backup's
// config.json is restored: programs the agent starts and paths it writes or
// deletes in. Restoring a backup must never make the agent run a different
// program (the token alone gives no OS access otherwise), and the paths of
// another PC would not fit here anyway.
var restoreMachineKeys = []string{"et_path", "et_exe_name", "et_args", "obs_path", "ffmpeg_path",
	"log_file", "live_homepath", "replay_homepath", "rotate_pk3_homepath", "disk_path"}

// currentMachineKeys reads those keys from the current config.json as they
// are written there (absent = null, which leaves the restored value empty).
func currentMachineKeys() map[string]any {
	out := map[string]any{}
	cur := map[string]json.RawMessage{}
	if b, err := os.ReadFile(configPath); err == nil {
		_ = json.Unmarshal(b, &cur)
	}
	for _, k := range restoreMachineKeys {
		if v, ok := cur[k]; ok {
			out[k] = v
		} else {
			out[k] = nil
		}
	}
	return out
}

// restoreBackup writes the files (config.json only if withConfig) after saving
// the current ones. Returns what it wrote.
func restoreBackup(files map[string][]byte, withConfig bool) (written []string, saved string, err error) {
	if !withConfig {
		delete(files, "config.json")
	}
	if c, ok := files["config.json"]; ok {
		keep := map[string]any{"token": cfg.Token, "listen": cfg.Listen}
		for k, v := range currentMachineKeys() {
			keep[k] = v
		}
		if c, err = setJSONKeys(c, keep); err != nil {
			return nil, "", fmt.Errorf("config.json: %v", err)
		}
		files["config.json"] = c
	}
	if len(files) == 0 {
		return nil, "", fmt.Errorf("nothing to restore")
	}
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	// the files that are about to be replaced, in case the backup was the wrong one
	saved = filepath.Join(agentDir(), "backup-before-restore-"+time.Now().Format("20060102-150405")+".tar.gz")
	var buf bytes.Buffer
	if _, err := writeBackupArchive(&buf, names); err == nil {
		if err := os.WriteFile(saved, buf.Bytes(), 0600); err != nil {
			saved = ""
		}
	} else {
		saved = ""
	}

	for _, n := range names {
		f, _ := backupLookup(n)
		mode := os.FileMode(0644)
		if f.secret {
			mode = 0600
		}
		p := backupPath(n)
		tmp := p + ".restore"
		if err := os.WriteFile(tmp, files[n], mode); err != nil {
			return written, saved, fmt.Errorf("%s: %v", n, err)
		}
		if err := os.Rename(tmp, p); err != nil {
			_ = os.Remove(tmp)
			return written, saved, fmt.Errorf("%s: %v", n, err)
		}
		_ = os.Chmod(p, mode)
		written = append(written, n)
	}
	return written, saved, nil
}

/* ---------------------------------- HTTP ---------------------------------- */

func handleBackup(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, 405, map[string]string{"error": "GET"})
		return
	}
	var buf bytes.Buffer
	done, err := writeBackupArchive(&buf, allBackupNames())
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	log.Printf("backup: archive with %s sent", strings.Join(done, ", "))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="wolftv-agent-backup.tar.gz"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

func handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "POST"})
		return
	}
	if rp != nil && replay.isActive() {
		writeJSON(w, 409, map[string]string{"error": "a replay is in flight; retry once it finishes"})
		return
	}
	body, err := readLimited(r, backupMaxTotal)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	files, skipped, err := readBackupArchive(bytes.NewReader(body))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	withConfig := r.URL.Query().Get("config") != "0"
	written, saved, err := restoreBackup(files, withConfig)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error(), "written": written})
		return
	}
	log.Printf("backup: restored %s (previous files: %s) -- restarting", strings.Join(written, ", "), filepath.Base(saved))
	res := map[string]any{"ok": true, "restored": written, "skipped": skipped, "saved": filepath.Base(saved), "restarting": true}
	// everything restored is read at start-up: restart like /restart (ET keeps running)
	if err := reexec(); err != nil {
		log.Println("backup: re-exec failed, staying up:", err)
		res["restarting"] = false
		res["note"] = "restored, but the restart failed: restart the agent to apply (" + err.Error() + ")"
		writeJSON(w, 200, res)
		return
	}
	writeJSON(w, 200, res)
	goGuarded("restore-exit", func() {
		time.Sleep(400 * time.Millisecond)
		os.Exit(0)
	})
}
