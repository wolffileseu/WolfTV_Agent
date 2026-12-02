//go:build windows

package main

// Windows-specific process control and defaults.
// Selected automatically by the Go build tag on `go build` for Windows.

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"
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

// Console mode flags (wincon.h).
const (
	enableQuickEditMode = 0x0040
	enableExtendedFlags = 0x0080
)

var procSetConsoleMode = syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")

// disableQuickEdit turns off QuickEdit on the agent's console window, so a
// click into it can no longer start a selection that freezes every console
// write. Returns changed=false with no error when there is no console (e.g.
// output redirected) or QuickEdit is already off.
func disableQuickEdit() (changed bool, err error) {
	h, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	if err != nil {
		return false, nil
	}
	var mode uint32
	if err := syscall.GetConsoleMode(h, &mode); err != nil {
		return false, nil // stdin is not a console
	}
	if mode&enableQuickEditMode == 0 {
		return false, nil
	}
	newMode := (mode &^ enableQuickEditMode) | enableExtendedFlags
	if r, _, e := procSetConsoleMode.Call(uintptr(h), uintptr(newMode)); r == 0 {
		return false, e
	}
	return true, nil
}

var procSetConsoleTitleW = syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleTitleW")

// setConsoleTitle sets the console window title (no-op without a console).
func setConsoleTitle(s string) {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return
	}
	_, _, _ = procSetConsoleTitleW.Call(uintptr(unsafe.Pointer(p)))
}

// consoleInteractive reports whether stdin is a console window (so typed
// commands can arrive).
func consoleInteractive() bool {
	h, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	if err != nil {
		return false
	}
	var mode uint32
	return syscall.GetConsoleMode(h, &mode) == nil
}
