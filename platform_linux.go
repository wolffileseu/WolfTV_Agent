//go:build linux

package main

// Linux-specific process control and defaults.
// Selected automatically by the Go build tag on `go build` for Linux.

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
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

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// setConsoleTitle sets the terminal title via an OSC escape, only when stdout
// is a terminal (never into a redirected log / journal).
func setConsoleTitle(s string) {
	if !isTerminal(os.Stdout) {
		return
	}
	if console != nil {
		fmt.Fprintf(console, "\033]0;%s\007", s)
	}
}

// consoleInteractive reports whether stdin is a terminal.
func consoleInteractive() bool { return isTerminal(os.Stdin) }

// linuxRawConsole is the terminal with canonical mode and echo off (signals
// such as Ctrl+C keep working).
type linuxRawConsole struct {
	fd        uintptr
	orig, raw syscall.Termios
	r         *bufio.Reader
}

func termios(fd uintptr, req uintptr, t *syscall.Termios) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(t))); e != 0 {
		return e
	}
	return nil
}

func openRawConsole() (rawConsole, error) {
	if !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
		return nil, nil // not interactive: line mode
	}
	c := &linuxRawConsole{fd: os.Stdin.Fd(), r: bufio.NewReader(os.Stdin)}
	if err := termios(c.fd, syscall.TCGETS, &c.orig); err != nil {
		return nil, err
	}
	c.raw = c.orig
	c.raw.Lflag &^= syscall.ICANON | syscall.ECHO
	c.raw.Cc[syscall.VMIN] = 1
	c.raw.Cc[syscall.VTIME] = 0
	if err := termios(c.fd, syscall.TCSETS, &c.raw); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *linuxRawConsole) NextRune() (rune, error) {
	r, _, err := c.r.ReadRune()
	return r, err
}

func (c *linuxRawConsole) Restore() { _ = termios(c.fd, syscall.TCSETS, &c.orig) }
func (c *linuxRawConsole) Reapply() { _ = termios(c.fd, syscall.TCSETS, &c.raw) }

// setConsoleIcon is Windows-only (terminal icons are not settable on Linux).
func setConsoleIcon() string { return "" }
