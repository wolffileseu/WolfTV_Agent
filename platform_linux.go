//go:build linux

package main

// Linux-specific process control and defaults.
// Selected automatically by the Go build tag on `go build` for Linux.

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// killProcessByName terminates all processes with the given name.
// pkill -f matches against the full command line, which is what we want for
// ET (the binary may be launched via a path) and OBS.
func killProcessByName(exeName string) error {
	// Strip a trailing .exe if a Windows-style name sneaks in from config.
	name := exeName
	if len(name) > 4 && name[len(name)-4:] == ".exe" {
		name = name[:len(name)-4]
	}
	_, err := runBounded(15*time.Second, "pkill", "-f", name)
	return err
}

// defaultDiskPath is the volume the system monitor reports by default.
func defaultDiskPath() string {
	return "/"
}

// platformName is reported in /status for debugging.
const platformName = "linux"

// killProcessByNameExcept kills every process matching the name except
// keepPID (0 = kill all).
func killProcessByNameExcept(exeName string, keepPID int) error {
	if keepPID <= 0 {
		return killProcessByName(exeName)
	}
	name := strings.TrimSuffix(exeName, ".exe")
	out, err := runBounded(5*time.Second, "pgrep", "-f", name)
	if err != nil && len(out) == 0 {
		return nil // pgrep exits 1 when nothing matches
	}
	for _, f := range strings.Fields(string(out)) {
		pid, perr := strconv.Atoi(f)
		if perr != nil || pid == keepPID || pid == os.Getpid() {
			continue
		}
		if p, ferr := os.FindProcess(pid); ferr == nil {
			_ = p.Kill()
		}
	}
	return nil
}

// disableQuickEdit is a Windows console concern; nothing to do on Linux.
func disableQuickEdit() (changed bool, err error) { return false, nil }
