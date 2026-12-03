package main

/* -------------- ffmpeg's log: sound level, silence and errors --------------
 *
 * ffmpeg writes its log into overlay/ffmpeg.log -- a file, not a pipe to the
 * agent: ffmpeg outlives an agent restart and must not die of a broken pipe.
 * Its sound chain measures the peak level of what goes on air five times a
 * second (astats + ametadata print). ffLogLoop reads the new lines:
 *
 *   level lines   -> the stream's audio level (/status audio.level/db), the
 *                    silence check (audio_silence_sec, alert "audio-silent",
 *                    audio_autofix sends snd_restart), the panel's meter;
 *   warnings and errors -> the reason shown when ffmpeg exits.
 *
 * The file is cut back to empty when it passes 512 KB.
 */

import (
	"bytes"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ffLogMax      = 512 << 10
	meterKey      = "lavfi.astats.Overall.Peak_level="
	meterStale    = 5 * time.Second
	silentBelowDB = -80.0 // the same as the OBS meter's 0.0001
)

// meterFilter is the measuring part of ffmpeg's -af (0.2 s blocks at 48 kHz).
const meterFilter = ",asetnsamples=n=9600:p=0,astats=metadata=1:reset=1,ametadata=mode=print:key=lavfi.astats.Overall.Peak_level"

var fflog struct {
	sync.Mutex
	off       int64
	partial   []byte
	errs      tailBuffer
	meterAt   time.Time
	wasSilent bool
}

func ffLogPath() string { return filepath.Join(overlayDir(), "ffmpeg.log") }

// openFFLog starts a fresh log for a new ffmpeg (0600: ffmpeg prints its
// output URL, which holds the stream key).
func openFFLog() (*os.File, error) {
	if err := os.MkdirAll(overlayDir(), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(ffLogPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND|os.O_TRUNC, 0600)
	if err != nil {
		return nil, err
	}
	fflog.Lock()
	fflog.off, fflog.partial = 0, nil
	fflog.errs = tailBuffer{n: 2048}
	fflog.Unlock()
	return f, nil
}

// ffLogLine sorts one log line. meter: a level line (db = its value);
// msg != "": a warning/error worth keeping. Pure (tested).
func ffLogLine(line string) (meter bool, db float64, msg string) {
	if i := strings.Index(line, meterKey); i >= 0 {
		v, err := strconv.ParseFloat(strings.TrimSpace(line[i+len(meterKey):]), 64)
		if err != nil || math.IsNaN(v) {
			return false, 0, ""
		}
		if math.IsInf(v, -1) || v < -120 {
			v = -120
		}
		return true, v, ""
	}
	for _, quiet := range []string{"[info] ", "[verbose] ", "[debug] ", "[trace] "} {
		if strings.Contains(line, quiet) {
			return false, 0, ""
		}
	}
	for _, tag := range []string{"[warning] ", "[error] ", "[fatal] ", "[panic] "} {
		line = strings.Replace(line, tag, "", 1)
	}
	return false, 0, strings.TrimSpace(line)
}

// ffLogPoll reads what ffmpeg wrote since the last call.
func ffLogPoll() {
	fflog.Lock()
	defer fflog.Unlock()
	f, err := os.Open(ffLogPath())
	if err != nil {
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return
	}
	if fi.Size() < fflog.off { // cut back (by us, or a new ffmpeg)
		fflog.off, fflog.partial = 0, nil
	}
	if _, err := f.Seek(fflog.off, io.SeekStart); err != nil {
		return
	}
	buf, _ := io.ReadAll(io.LimitReader(f, 1<<20))
	fflog.off += int64(len(buf))
	data := append(fflog.partial, buf...)
	last := bytes.LastIndexByte(data, '\n')
	if last < 0 {
		fflog.partial = data
		return
	}
	fflog.partial = append([]byte(nil), data[last+1:]...)
	peak, got := -1000.0, false
	for _, l := range strings.Split(string(data[:last]), "\n") {
		meter, db, msg := ffLogLine(strings.TrimRight(l, "\r"))
		switch {
		case meter:
			got = true
			if db > peak {
				peak = db
			}
		case msg != "":
			_, _ = fflog.errs.Write([]byte(msg + "\n"))
		}
	}
	if got {
		meterUpdate(peak, time.Now())
	}
	if fflog.off > ffLogMax && fi.Size() <= fflog.off {
		if os.Truncate(ffLogPath(), 0) == nil {
			fflog.off, fflog.partial = 0, nil
		}
	}
}

// meterUpdate feeds a measured peak into the shared audio state (the same
// fields the OBS meter fills). Called with fflog held.
func meterUpdate(db float64, now time.Time) {
	st.mu.Lock()
	if !st.audioMonUp || now.Sub(fflog.meterAt) > meterStale {
		st.audioLastLoud = now // grace after (re)start, like the OBS meter
	}
	st.audioMonUp = true
	st.audioLevel = math.Pow(10, db/20)
	if db > silentBelowDB {
		st.audioLastLoud = now
	}
	st.mu.Unlock()
	fflog.meterAt = now
}

// ffLastError is the last warning/error ffmpeg logged (for "ffmpeg exited").
func ffLastError() string {
	fflog.Lock()
	defer fflog.Unlock()
	msg := fflog.errs.String()
	if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
		msg = msg[i+1:]
	}
	return msg
}

// ffLogLoop reads the log twice a second and watches for silence.
func ffLogLoop() {
	for {
		time.Sleep(500 * time.Millisecond)
		if obsOn() {
			continue
		}
		ffLogPoll()
		fflog.Lock()
		stale := time.Since(fflog.meterAt) > meterStale
		fflog.Unlock()
		st.mu.Lock()
		if stale {
			st.audioMonUp = false
		}
		silent := st.audioMonUp && time.Since(st.audioLastLoud) > time.Duration(cfg.AudioSilenceSec)*time.Second
		st.mu.Unlock()
		fflog.Lock()
		was := fflog.wasSilent
		fflog.wasSilent = silent
		fflog.Unlock()
		switch {
		case silent && !was:
			log.Printf("audio: WARNING the stream has been silent for %ds", cfg.AudioSilenceSec)
			if cfg.AudioAutoFix {
				st.mu.Lock()
				if time.Since(st.lastAudioFix) > 5*time.Minute && st.pipeExecLocked("snd_restart") {
					st.lastAudioFix = time.Now()
					log.Println("audio: auto-fix sent (snd_restart)")
				}
				st.mu.Unlock()
			}
		case !silent && was:
			log.Println("audio: stream sound is back")
		}
	}
}

// audioDB turns a linear level into dBFS for /status (-120 = nothing).
func audioDB(level float64) float64 {
	if level <= 0 {
		return -120
	}
	db := 20 * math.Log10(level)
	if db < -120 {
		db = -120
	}
	return math.Round(db*10) / 10
}
