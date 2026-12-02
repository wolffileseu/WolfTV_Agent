//go:build windows

package main

// Windows-specific process control and defaults.
// Selected automatically by the Go build tag on `go build` for Windows.

import (
	"fmt"
	"time"
)

// killProcessByName terminates all processes with the given image name.
func killProcessByName(exeName string) error {
	_, err := runBounded(15*time.Second, "taskkill", "/IM", exeName, "/F")
	return err
}

// defaultDiskPath is the volume the system monitor reports by default.
func defaultDiskPath() string {
	return "C:\\"
}

// platformName is reported in /status for debugging.
const platformName = "windows"

// killProcessByNameExcept kills every process with the image name except
// keepPID (0 = kill all). taskkill applies /FI on top of /IM.
func killProcessByNameExcept(exeName string, keepPID int) error {
	args := []string{"/F", "/IM", exeName}
	if keepPID > 0 {
		args = append(args, "/FI", fmt.Sprintf("PID ne %d", keepPID))
	}
	_, err := runBounded(15*time.Second, "taskkill", args...)
	return err
}
