package main

// Size-based rotation of the agent log, so a 24/7 agent never fills the disk.
//
// When the file would grow past log_max_mb it is renamed to <log>.1 (older
// ones shift to .2 .. .log_keep, the oldest is deleted) and a fresh file is
// started. If a rename fails -- on Windows a viewer may hold the file open
// without delete sharing -- logging simply continues in the current file and
// rotation is retried after another log_max_mb; a log line is never lost.

import (
	"fmt"
	"os"
	"sync"
)

type rotatingFile struct {
	mu   sync.Mutex
	path string
	max  int64 // <= 0: never rotate
	keep int
	f    *os.File
	size int64 // bytes written since the last rotation attempt (or file size)
}

func openRotating(path string, maxBytes int64, keep int) (*rotatingFile, error) {
	if keep < 1 {
		keep = 1
	}
	r := &rotatingFile{path: path, max: maxBytes, keep: keep}
	if err := r.openLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingFile) openLocked() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	r.f = f
	r.size = 0
	if fi, err := f.Stat(); err == nil {
		r.size = fi.Size()
	}
	return nil
}

// Write appends p, rotating first when p would push the file past max.
func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		if err := r.openLocked(); err != nil {
			return 0, err
		}
	}
	if r.max > 0 && r.size > 0 && r.size+int64(len(p)) > r.max {
		r.rotateLocked()
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotateLocked shifts <log>.N-1 -> .N ... <log> -> .1 and reopens <log>.
func (r *rotatingFile) rotateLocked() {
	_ = r.f.Close()
	r.f = nil
	name := func(i int) string { return fmt.Sprintf("%s.%d", r.path, i) }
	_ = os.Remove(name(r.keep))
	for i := r.keep - 1; i >= 1; i-- {
		_ = os.Rename(name(i), name(i+1))
	}
	renameErr := os.Rename(r.path, name(1))
	if err := r.openLocked(); err != nil {
		return // next Write retries the open
	}
	if renameErr != nil {
		// Could not move the live file away: keep appending to it and try
		// again after another max bytes.
		r.size = 0
		fmt.Fprintf(r.f, "[log: rotation failed (%v) -- continuing in this file]\n", renameErr)
	}
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}
