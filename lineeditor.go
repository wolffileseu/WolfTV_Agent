package main

// A minimal line editor for the agent window, so log output never tears up
// what the operator is typing.
//
// The terminal is put into "raw" input mode (no line buffering, no echo -- see
// openRawConsole in platform_*.go) and the agent owns the input line: a
// "> " prompt plus the characters typed so far, always the bottom line of the
// window. Every console write (log lines, command answers) goes through
// lineEditor.Write, which erases that line, prints the output, and redraws
// the prompt with the half-typed command below it.
//
// Keys: printable characters, Backspace, Enter, Ctrl+U (clear line), Up/Down
// (command history). Everything else is ignored.
//
// Only plain "\r" and spaces are used for erasing (no VT output sequences),
// which works in every Windows console and every terminal. If raw mode cannot
// be enabled the agent falls back to consoleInputLoop (line mode).

import (
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

const editorPrompt = "> "
const editorHistoryLen = 50

type lineEditor struct {
	mu     sync.Mutex
	out    io.Writer
	active bool // prompt is shown (raw input running)
	buf    []rune
	drawn  int // runes currently drawn on the input line (prompt included)

	hist  []string
	hpos  int    // index into hist while browsing; len(hist) = new line
	saved string // the unfinished line, kept while browsing history

	esc    int // escape-sequence state: 0 none, 1 got ESC, 2 inside CSI/SS3
	lastCR bool
}

func newLineEditor(out io.Writer) *lineEditor { return &lineEditor{out: out} }

// editor is the agent's line editor (nil until main sets it up).
var editor *lineEditor

// Write prints output above the input line. Used as the async console's sink.
func (e *lineEditor) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.active {
		return e.out.Write(p)
	}
	e.eraseLocked()
	n, err := e.out.Write(p)
	if len(p) > 0 && p[len(p)-1] != '\n' && !isInvisible(p) {
		_, _ = io.WriteString(e.out, "\n")
	}
	e.drawLocked()
	return n, err
}

// isInvisible reports output that does not move the cursor (a terminal title
// escape sequence), after which no newline must be added.
func isInvisible(p []byte) bool { return len(p) > 0 && p[0] == 0x1b }

func (e *lineEditor) eraseLocked() {
	if e.drawn == 0 {
		return
	}
	_, _ = io.WriteString(e.out, "\r"+strings.Repeat(" ", e.drawn)+"\r")
	e.drawn = 0
}

func (e *lineEditor) drawLocked() {
	s := editorPrompt + string(e.buf)
	_, _ = io.WriteString(e.out, "\r"+s)
	e.drawn = len([]rune(s))
}

// start shows the prompt; from now on output is printed above it.
func (e *lineEditor) start() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.active {
		e.active = true
		e.drawLocked()
	}
}

// stop removes the prompt and goes back to plain pass-through output.
func (e *lineEditor) stop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active {
		e.eraseLocked()
		e.active = false
	}
}

// feed processes one typed character. It returns a finished command line
// (done=true) when Enter completes a non-empty line.
func (e *lineEditor) feed(r rune) (line string, done bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	switch e.esc { // swallow escape sequences (arrows, F-keys, ...)
	case 1:
		if r == '[' || r == 'O' {
			e.esc = 2
		} else {
			e.esc = 0
		}
		return "", false
	case 2:
		if r >= 0x40 && r <= 0x7e { // final byte
			e.esc = 0
			switch r {
			case 'A':
				e.historyLocked(-1)
			case 'B':
				e.historyLocked(+1)
			}
		}
		return "", false
	}

	wasCR := e.lastCR
	e.lastCR = r == '\r'
	switch {
	case r == '\n' && wasCR: // second half of CR LF
		return "", false
	case r == '\r' || r == '\n':
		line = strings.TrimSpace(string(e.buf))
		e.buf = e.buf[:0]
		e.saved = ""
		if line != "" && (len(e.hist) == 0 || e.hist[len(e.hist)-1] != line) {
			e.hist = append(e.hist, line)
			if len(e.hist) > editorHistoryLen {
				e.hist = e.hist[len(e.hist)-editorHistoryLen:]
			}
		}
		e.hpos = len(e.hist)
		e.redrawLocked()
		return line, line != ""
	case r == 0x1b:
		e.esc = 1
	case r == 0x08 || r == 0x7f: // Backspace
		if len(e.buf) > 0 {
			e.buf = e.buf[:len(e.buf)-1]
			_, _ = io.WriteString(e.out, "\b \b")
			e.drawn--
		}
	case r == 0x15: // Ctrl+U
		e.buf = e.buf[:0]
		e.redrawLocked()
	case r < 0x20: // other control keys (Tab, Ctrl+...): ignore
	default:
		e.buf = append(e.buf, r)
		_, _ = io.WriteString(e.out, string(r))
		e.drawn++
	}
	return "", false
}

func (e *lineEditor) redrawLocked() {
	if !e.active {
		return
	}
	e.eraseLocked()
	e.drawLocked()
}

// historyLocked moves through the command history (dir -1 = older).
func (e *lineEditor) historyLocked(dir int) {
	if len(e.hist) == 0 {
		return
	}
	if e.hpos == len(e.hist) {
		e.saved = string(e.buf)
	}
	n := e.hpos + dir
	if n < 0 || n > len(e.hist) {
		return
	}
	e.hpos = n
	if n == len(e.hist) {
		e.buf = []rune(e.saved)
	} else {
		e.buf = []rune(e.hist[n])
	}
	e.redrawLocked()
}

// rawConsole is an input terminal switched to raw mode.
type rawConsole interface {
	NextRune() (rune, error)
	Restore() // back to the mode found at startup
	Reapply() // raw mode again (after a failed re-exec)
}

var (
	rawConsoleMu sync.Mutex
	activeRaw    rawConsole
)

// restoreConsole puts the terminal back into normal mode. Called before the
// agent exits or hands the console to a re-exec'd replacement.
func restoreConsole() {
	rawConsoleMu.Lock()
	defer rawConsoleMu.Unlock()
	if activeRaw != nil {
		activeRaw.Restore() // first: must happen even if a wedged console blocks stop()
		if editor != nil {
			editor.stop()
		}
	}
}

// restoreConsoleBounded is restoreConsole for exit paths: it never waits more
// than a second, even if the console is wedged.
func restoreConsoleBounded() { runWithin(time.Second, restoreConsole) }

// reapplyConsole re-enters raw mode after restoreConsole (re-exec failed).
func reapplyConsole() {
	rawConsoleMu.Lock()
	defer rawConsoleMu.Unlock()
	if activeRaw != nil {
		activeRaw.Reapply()
		if editor != nil {
			editor.start()
		}
	}
}

// startConsoleInput runs the interactive input: the line editor in raw mode
// if the terminal allows it, otherwise plain line mode.
func startConsoleInput() {
	rc, err := openRawConsole()
	if err != nil || rc == nil || editor == nil {
		if err != nil {
			log.Printf("console: raw input unavailable (%v) -- using line mode", err)
		}
		goGuarded("console-input", func() { consoleInputLoop(os.Stdin) })
		return
	}
	rawConsoleMu.Lock()
	activeRaw = rc
	rawConsoleMu.Unlock()
	editor.start()
	goGuarded("console-input", func() { rawInputLoop(rc, editor) })

	// Ctrl+C / window close / SIGTERM: leave the terminal usable on the way out.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	goGuarded("console-signal", func() {
		s := <-sig
		restoreConsoleBounded()
		log.Printf("console: %v received -- exiting", s)
		console.flush(time.Second)
		os.Exit(130)
	})
}

// rawInputLoop feeds typed characters to the editor and runs finished lines.
func rawInputLoop(rc interface{ NextRune() (rune, error) }, e *lineEditor) {
	for {
		r, err := rc.NextRune()
		if err != nil {
			e.stop()
			return
		}
		if line, done := e.feed(r); done {
			log.Printf("console: > %s", maskSecrets(line))
			goGuarded("console-cmd", func() { runConsoleCommand(line, consoleOut) })
		}
	}
}
