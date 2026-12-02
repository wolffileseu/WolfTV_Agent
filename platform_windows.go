//go:build windows

package main

// Windows-specific process control and defaults.
// Selected automatically by the Go build tag on `go build` for Windows.

import (
	"fmt"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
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

const (
	enableLineInput            = 0x0002
	enableEchoInput            = 0x0004
	enableVirtualTerminalInput = 0x0200
)

// winRawConsole is the console input buffer with line input and echo off,
// read one UTF-16 chunk at a time with ReadConsoleW.
type winRawConsole struct {
	h         syscall.Handle
	orig, raw uint32
	pend      []rune
	buf       [256]uint16
}

func setConsoleMode(h syscall.Handle, m uint32) error {
	if r, _, e := procSetConsoleMode.Call(uintptr(h), uintptr(m)); r == 0 {
		return e
	}
	return nil
}

// openRawConsole switches the console input to raw mode (Ctrl+C keeps
// working: processed input stays on). VT input -- for the arrow keys -- is
// used when the console supports it.
func openRawConsole() (rawConsole, error) {
	h, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	if err != nil {
		return nil, err
	}
	var mode uint32
	if err := syscall.GetConsoleMode(h, &mode); err != nil {
		return nil, err
	}
	raw := mode &^ (enableLineInput | enableEchoInput)
	if setConsoleMode(h, raw|enableVirtualTerminalInput) == nil {
		raw |= enableVirtualTerminalInput
	} else if err := setConsoleMode(h, raw); err != nil {
		return nil, err
	}
	return &winRawConsole{h: h, orig: mode, raw: raw}, nil
}

func (c *winRawConsole) NextRune() (rune, error) {
	for len(c.pend) == 0 {
		var n uint32
		if err := syscall.ReadConsole(c.h, &c.buf[0], uint32(len(c.buf)), &n, nil); err != nil {
			return 0, err
		}
		c.pend = utf16.Decode(c.buf[:n])
	}
	r := c.pend[0]
	c.pend = c.pend[1:]
	return r, nil
}

func (c *winRawConsole) Restore() { _ = setConsoleMode(c.h, c.orig) }
func (c *winRawConsole) Reapply() { _ = setConsoleMode(c.h, c.raw) }

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procGetConsoleWindow    = syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleWindow")
	procGetModuleHandleW    = syscall.NewLazyDLL("kernel32.dll").NewProc("GetModuleHandleW")
	procLoadImageW          = user32.NewProc("LoadImageW")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
)

var procSetConsoleIcon = syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleIcon")

// setConsoleIcon puts the WolfTV icon (resource 1 of this exe, see winicon.go)
// on the console window and its taskbar button. A console window otherwise
// shows the icon of whoever created the console -- cmd.exe when Task
// Scheduler starts the agent through it.
//
// Two routes, both non-blocking: kernel32!SetConsoleIcon (undocumented but
// present since XP; the console host then updates title bar and taskbar
// itself) and WM_SETICON via SendMessageTimeout/ABORTIFHUNG as a fallback.
// Windows Terminal draws its own tab icons and ignores both. Returns a short
// description of what happened, for the log.
func setConsoleIcon() string {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return "no console window"
	}
	hmod, _, _ := procGetModuleHandleW.Call(0)
	const (
		imageIcon       = 1
		lrShared        = 0x8000
		smCxIcon        = 11
		smCxSmIcon      = 49
		wmSetIcon       = 0x0080
		iconSmall       = 0
		iconBig         = 1
		smtoAbortIfHung = 0x0002
	)
	var res []string
	var small uintptr
	for _, v := range []struct {
		which, metric uintptr
		name          string
	}{{iconBig, smCxIcon, "big"}, {iconSmall, smCxSmIcon, "small"}} {
		size, _, _ := procGetSystemMetrics.Call(v.metric)
		hicon, _, lerr := procLoadImageW.Call(hmod, 1 /* MAKEINTRESOURCE(1) */, imageIcon, size, size, lrShared)
		if hicon == 0 {
			res = append(res, fmt.Sprintf("%s icon %dpx: LoadImage failed: %v", v.name, size, lerr))
			continue
		}
		if v.which == iconSmall {
			small = hicon
		}
		var out uintptr
		ok, _, serr := procSendMessageTimeoutW.Call(hwnd, wmSetIcon, v.which, hicon, smtoAbortIfHung, 1000, uintptr(unsafe.Pointer(&out)))
		if ok == 0 {
			res = append(res, fmt.Sprintf("WM_SETICON %s: %v", v.name, serr))
		} else {
			res = append(res, fmt.Sprintf("WM_SETICON %s ok", v.name))
		}
	}
	if small != 0 && procSetConsoleIcon.Find() == nil {
		if ok, _, err := procSetConsoleIcon.Call(small); ok == 0 {
			res = append(res, fmt.Sprintf("SetConsoleIcon: %v", err))
		} else {
			res = append(res, "SetConsoleIcon ok")
		}
	}
	return strings.Join(res, ", ")
}
