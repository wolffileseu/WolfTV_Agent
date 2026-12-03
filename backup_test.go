package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetJSONKeysKeepsOrder(t *testing.T) {
	in := []byte(`{"listen":"0.0.0.0:1","et_path":"C:\\ET","token":"old-token-0123456789","n":5}`)
	out, err := setJSONKeys(in, map[string]any{"token": "new-token-0123456789", "listen": "0.0.0.0:8788", "extra": "x"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `"token": "new-token-0123456789"`) || !strings.Contains(s, `"listen": "0.0.0.0:8788"`) || !strings.Contains(s, `"et_path": "C:\\ET"`) {
		t.Fatalf("values: %s", s)
	}
	if strings.Index(s, `"listen"`) > strings.Index(s, `"et_path"`) || strings.Index(s, `"token"`) > strings.Index(s, `"n"`) || strings.Index(s, `"extra"`) < strings.Index(s, `"n"`) {
		t.Fatalf("order: %s", s)
	}
	if _, err := setJSONKeys([]byte(`[1]`), nil); err == nil {
		t.Fatal("array accepted")
	}
}

func TestBackupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldCfg := configPath, cfg
	defer func() { configPath, cfg = oldPath, oldCfg }()
	configPath = filepath.Join(dir, "config.json")
	cfg.Token, cfg.Listen = "current-token-0123456789", "127.0.0.1:9999"
	write := func(n, s string) {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("config.json", `{"token":"backup-token-0123456789","listen":"0.0.0.0:8788","et_path":"/et","ffmpeg_path":"/evil","twitch_channel":"wolftv"}`)
	write("chat.json", `{"enabled":true}`)
	write("stream-target.json", `{"service":"twitch","key":"live_x"}`)
	write("wolffiles-agent.log", "not in the backup")

	var buf bytes.Buffer
	done, err := writeBackupArchive(&buf, allBackupNames())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(done, ",") != "config.json,chat.json,stream-target.json" {
		t.Fatalf("saved %v", done)
	}
	files, skipped, err := readBackupArchive(bytes.NewReader(buf.Bytes()))
	if err != nil || len(skipped) != 0 || len(files) != 3 {
		t.Fatalf("read: %v %v %d", err, skipped, len(files))
	}

	write("chat.json", `{"enabled":false}`)
	write("stream-target.json", `{}`)
	// this machine: its own ET, no ffmpeg_path
	write("config.json", `{"token":"x","et_path":"/here/et","et_args":["+set","fs_game","legacy"]}`)
	written, saved, err := restoreBackup(files, true)
	if err != nil || len(written) != 3 || saved == "" {
		t.Fatalf("restore: %v %v %q", err, written, saved)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "chat.json")); string(b) != `{"enabled":true}` {
		t.Fatalf("chat.json = %s", b)
	}
	var c map[string]any
	b, _ := os.ReadFile(configPath)
	_ = json.Unmarshal(b, &c)
	if c["token"] != "current-token-0123456789" || c["listen"] != "127.0.0.1:9999" || c["et_path"] != "/here/et" ||
		c["ffmpeg_path"] != nil || c["twitch_channel"] != "wolftv" || len(c["et_args"].([]any)) != 3 {
		t.Fatalf("config.json = %s", b)
	}
	if st, _ := os.Stat(filepath.Join(dir, "stream-target.json")); st.Mode().Perm() != 0600 {
		t.Fatalf("stream-target.json mode %v", st.Mode())
	}
	if _, err := os.Stat(saved); err != nil || filepath.Dir(saved) != dir {
		t.Fatalf("no copy of the replaced files: %v", err)
	}

	// without config.json
	files, _, _ = readBackupArchive(bytes.NewReader(buf.Bytes()))
	written, _, err = restoreBackup(files, false)
	if err != nil || strings.Contains(strings.Join(written, ","), "config.json") {
		t.Fatalf("config=0: %v %v", err, written)
	}
}

func TestBackupRejects(t *testing.T) {
	if _, _, err := readBackupArchive(strings.NewReader("plain text")); err == nil {
		t.Fatal("non-gzip accepted")
	}
	dir := t.TempDir()
	oldPath := configPath
	defer func() { configPath = oldPath }()
	configPath = filepath.Join(dir, "config.json")
	_ = os.WriteFile(configPath, []byte(`{"token":"short"}`), 0644)
	var buf bytes.Buffer
	if _, err := writeBackupArchive(&buf, []string{"config.json"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readBackupArchive(bytes.NewReader(buf.Bytes())); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("bad config accepted: %v", err)
	}
	_ = os.WriteFile(filepath.Join(dir, "chat.json"), []byte(`{broken`), 0644)
	buf.Reset()
	_, _ = writeBackupArchive(&buf, []string{"chat.json"})
	if _, _, err := readBackupArchive(bytes.NewReader(buf.Bytes())); err == nil {
		t.Fatal("broken JSON accepted")
	}
}
