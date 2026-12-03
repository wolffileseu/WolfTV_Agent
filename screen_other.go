//go:build !linux

package main

import (
	"errors"
	"image"
)

// Windows streams one window by title (gdigrab): no stacking, no standby.
func screenShow(display, target, liveTitle, replayTitle string, rect image.Rectangle) (bool, bool, error) {
	return false, false, errors.New("not supported on this system")
}

const screenSupported = false

func screenPlace(display string, at map[string]image.Point) error { return nil }

func screenSize() (int, int) { return 0, 0 }
