//go:build windows

package main

// Windows-specific process control and defaults.
// Selected automatically by the Go build tag on `go build` for Windows.

import (
	"encoding/binary"
	"encoding/csv"
	"fmt"
	"os"
	"os/exec"
	"strconv"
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
// on the classic console window (conhost), whose title bar and taskbar button
// otherwise show the icon of whoever created the console -- cmd.exe when Task
// Scheduler starts the agent through it. Best effort and silent: Windows
// Terminal draws its own tab/taskbar icons and cannot be changed from here.
// Never blocks (SendMessageTimeout with ABORTIFHUNG).
func setConsoleIcon() {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return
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
	var small uintptr
	for _, v := range []struct{ which, metric uintptr }{{iconBig, smCxIcon}, {iconSmall, smCxSmIcon}} {
		size, _, _ := procGetSystemMetrics.Call(v.metric)
		hicon, _, _ := procLoadImageW.Call(hmod, 1 /* MAKEINTRESOURCE(1) */, imageIcon, size, size, lrShared)
		if hicon == 0 {
			continue
		}
		if v.which == iconSmall {
			small = hicon
		}
		var out uintptr
		_, _, _ = procSendMessageTimeoutW.Call(hwnd, wmSetIcon, v.which, hicon, smtoAbortIfHung, 1000, uintptr(unsafe.Pointer(&out)))
	}
	if small != 0 && procSetConsoleIcon.Find() == nil {
		_, _, _ = procSetConsoleIcon.Call(small)
	}
}

var procGetExtendedTcpTable = syscall.NewLazyDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// pidListeningOn returns the PID of the process listening on TCP port (IPv4,
// any local address), or 0 if none / unknown. Uses GetExtendedTcpTable with
// TCP_TABLE_OWNER_PID_LISTENER: rows of MIB_TCPROW_OWNER_PID (6 x uint32:
// state, local addr, local port in network order, remote addr, remote port,
// owning PID).
func pidListeningOn(port int) int {
	if procGetExtendedTcpTable.Find() != nil {
		return 0
	}
	const afInet, tcpTableOwnerPidListener = 2, 3
	size := uint32(64 * 1024)
	for try := 0; try < 3; try++ {
		buf := make([]byte, size)
		r, _, _ := procGetExtendedTcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)),
			0, afInet, tcpTableOwnerPidListener, 0)
		if r == 122 { // ERROR_INSUFFICIENT_BUFFER: size now holds what is needed
			size += 4096
			continue
		}
		if r != 0 || len(buf) < 4 {
			return 0
		}
		n := int(binary.LittleEndian.Uint32(buf[0:4]))
		for i := 0; i < n; i++ {
			off := 4 + i*24
			if off+24 > len(buf) {
				break
			}
			if int(buf[off+8])<<8|int(buf[off+9]) == port {
				return int(binary.LittleEndian.Uint32(buf[off+20 : off+24]))
			}
		}
		return 0
	}
	return 0
}

// pidsByName lists the PIDs of processes with the image name exeName.
func pidsByName(exeName string) []int {
	if exeName == "" {
		return nil
	}
	out, err := runBounded(10*time.Second, "tasklist", "/FI", "IMAGENAME eq "+exeName, "/FO", "CSV", "/NH")
	if err != nil && len(out) == 0 {
		return nil
	}
	recs, _ := csv.NewReader(strings.NewReader(string(out))).ReadAll()
	var pids []int
	for _, r := range recs {
		if len(r) < 2 || !strings.EqualFold(r[0], exeName) {
			continue // "INFO: No tasks are running..." and friends
		}
		if pid, err := strconv.Atoi(r[1]); err == nil && pid != os.Getpid() {
			pids = append(pids, pid)
		}
	}
	return pids
}

type procCmd struct {
	pid  int
	args []string // [exe, whole command line]
}

// processCmdlines lists processes whose image name contains name, with their
// executable path and command line (WMI). The path comes first because the
// command line can be empty (another user's or an elevated process) while
// the path still names the install -- ensureOBS needs it to see that an OBS
// of obs_path already runs.
func processCmdlines(name string) []procCmd {
	b, _ := runBounded(15*time.Second, "powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Get-CimInstance Win32_Process -Filter \"Name like '%"+strings.ReplaceAll(name, "'", "")+"%'\" | ForEach-Object { \"$($_.ProcessId)`t$($_.Name)`t$($_.ExecutablePath) $($_.CommandLine)\" }")
	var out []procCmd
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) < 3 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(f[0]))
		if err != nil || pid == os.Getpid() {
			continue
		}
		out = append(out, procCmd{pid, []string{f[1], f[2]}})
	}
	return out
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	const processQueryLimitedInformation = 0x1000
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

// hideWindow: no console window for ffmpeg.
func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

func detach(c *exec.Cmd) { hideWindow(c) }
