//go:build linux

package main

// Linux-specific process control and defaults.
// Selected automatically by the Go build tag on `go build` for Linux.

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
func setConsoleIcon() {}

// pidListeningOn returns the PID of the process listening on TCP port (any
// local address), or 0 if none / unknown. Reads /proc: the socket inode from
// /proc/net/tcp{,6}, then the process whose fd points at it.
func pidListeningOn(port int) int {
	inodes := map[string]bool{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fl := strings.Fields(line)
			if len(fl) < 10 || fl[3] != "0A" { // 0A = LISTEN
				continue
			}
			i := strings.LastIndexByte(fl[1], ':')
			if p, err := strconv.ParseUint(fl[1][i+1:], 16, 16); err == nil && int(p) == port {
				inodes["socket:["+fl[9]+"]"] = true
			}
		}
	}
	if len(inodes) == 0 {
		return 0
	}
	procs, _ := os.ReadDir("/proc")
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		fds, _ := os.ReadDir("/proc/" + p.Name() + "/fd")
		for _, fd := range fds {
			if l, err := os.Readlink("/proc/" + p.Name() + "/fd/" + fd.Name()); err == nil && inodes[l] {
				return pid
			}
		}
	}
	return 0
}

// pidsByName lists the PIDs whose executable (or comm) is exeName.
func pidsByName(exeName string) []int {
	name := strings.TrimSuffix(exeName, ".exe")
	if name == "" {
		return nil
	}
	short := name
	if len(short) > 15 { // comm is truncated to 15 bytes
		short = short[:15]
	}
	var out []int
	procs, _ := os.ReadDir("/proc")
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		exe, _ := os.Readlink("/proc/" + p.Name() + "/exe")
		exe = strings.TrimSuffix(exe, " (deleted)")
		comm, _ := os.ReadFile("/proc/" + p.Name() + "/comm")
		if (exe != "" && (exe == name || strings.HasSuffix(exe, "/"+name))) || strings.TrimSpace(string(comm)) == short {
			out = append(out, pid)
		}
	}
	return out
}

type procCmd struct {
	pid  int
	args []string
}

// processCmdlines lists processes whose executable name contains name, with
// their argv (/proc).
func processCmdlines(name string) []procCmd {
	var out []procCmd
	procs, _ := os.ReadDir("/proc")
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		b, err := os.ReadFile("/proc/" + p.Name() + "/cmdline")
		if err != nil || len(b) == 0 {
			continue
		}
		args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		if strings.Contains(filepath.Base(args[0]), name) {
			out = append(out, procCmd{pid, args})
		}
	}
	return out
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// a zombie (Z) is dead for our purposes
	if i := strings.LastIndexByte(string(b), ')'); i > 0 && i+2 < len(b) && b[i+2] == 'Z' {
		return false
	}
	return true
}

func hideWindow(c *exec.Cmd) {}

// detach starts c in its own session: it outlives the agent (systemd
// KillMode=process, docker loop) like ET does.
func detach(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
