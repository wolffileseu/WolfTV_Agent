//go:build linux

package main

/* ------------------- what is on the virtual screen (Linux) -------------------
 *
 * Without OBS, ffmpeg records one fixed rectangle of the X screen. The live
 * ET, the replay ET and a standby picture all sit on that rectangle; the
 * agent decides which window is on top. Xvfb has no window manager, so the
 * X protocol's own stacking order is all there is: raising a window puts it
 * on air. See overlay.go for the decision (screenTarget).
 */

import (
	"fmt"
	"image"
	"os"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

type xScreen struct {
	mu      sync.Mutex
	conn    *xgb.Conn
	display string
	root    xproto.Window
	depth   byte
	visual  xproto.Visualid
	maxReq  int
	lsb     bool
	nameAt  xproto.Atom // _NET_WM_NAME
	sw, sh  int         // screen size

	standby     xproto.Window
	standbyPix  xproto.Pixmap
	standbyRect image.Rectangle
	standbyGen  int // standbyImageGen when the pixmap was drawn
}

var xs xScreen

func (s *xScreen) connect(display string) error {
	if s.conn != nil && s.display == display {
		return nil
	}
	s.reset()
	c, err := xgb.NewConnDisplay(display)
	if err != nil {
		return err
	}
	setup := xproto.Setup(c)
	scr := setup.DefaultScreen(c)
	s.conn, s.display, s.root = c, display, scr.Root
	s.sw, s.sh = int(scr.WidthInPixels), int(scr.HeightInPixels)
	s.depth, s.visual = scr.RootDepth, scr.RootVisual
	s.maxReq = int(setup.MaximumRequestLength) * 4
	s.lsb = setup.ImageByteOrder == xproto.ImageOrderLSBFirst
	bpp := 0
	for _, f := range setup.PixmapFormats {
		if f.Depth == s.depth {
			bpp = int(f.BitsPerPixel)
		}
	}
	if bpp != 32 {
		s.reset()
		return fmt.Errorf("X screen depth %d / %d bpp not supported for the standby picture", s.depth, bpp)
	}
	if r, err := xproto.InternAtom(c, false, uint16(len("_NET_WM_NAME")), "_NET_WM_NAME").Reply(); err == nil {
		s.nameAt = r.Atom
	}
	return nil
}

func (s *xScreen) reset() {
	if s.conn != nil {
		s.conn.Close()
	}
	s.conn, s.standby, s.standbyPix, s.standbyRect, s.standbyGen = nil, 0, 0, image.Rectangle{}, 0
}

func (s *xScreen) windowName(w xproto.Window) string {
	for _, at := range []xproto.Atom{s.nameAt, xproto.AtomWmName} {
		if at == 0 {
			continue
		}
		p, err := xproto.GetProperty(s.conn, false, w, at, xproto.GetPropertyTypeAny, 0, 64).Reply()
		if err == nil && p != nil && len(p.Value) > 0 {
			return string(p.Value)
		}
	}
	return ""
}

// stack returns the viewable top-level windows, bottom to top, with names.
func (s *xScreen) stack() ([]xproto.Window, []string, error) {
	tree, err := xproto.QueryTree(s.conn, s.root).Reply()
	if err != nil {
		return nil, nil, err
	}
	var ws []xproto.Window
	var names []string
	for _, w := range tree.Children {
		a, err := xproto.GetWindowAttributes(s.conn, w).Reply()
		if err != nil || a.MapState != xproto.MapStateViewable {
			continue
		}
		ws = append(ws, w)
		names = append(names, s.windowName(w))
	}
	return ws, names, nil
}

// ensureStandby (re)creates the standby window when the rectangle or the
// picture changed. Its background pixmap is repainted by the X server itself.
func (s *xScreen) ensureStandby(r image.Rectangle) error {
	gen := standbyImageGeneration()
	if s.standby != 0 && s.standbyRect == r && s.standbyGen == gen {
		return nil
	}
	if s.standby != 0 {
		xproto.DestroyWindow(s.conn, s.standby)
		xproto.FreePixmap(s.conn, s.standbyPix)
		s.standby, s.standbyPix = 0, 0
	}
	img := standbyImage(r.Dx(), r.Dy())
	pix, err := xproto.NewPixmapId(s.conn)
	if err != nil {
		return err
	}
	w, h := r.Dx(), r.Dy()
	xproto.CreatePixmap(s.conn, s.depth, pix, xproto.Drawable(s.root), uint16(w), uint16(h))
	gc, err := xproto.NewGcontextId(s.conn)
	if err != nil {
		return err
	}
	xproto.CreateGC(s.conn, gc, xproto.Drawable(pix), 0, nil)
	rows := (s.maxReq - 64) / (w * 4)
	if rows < 1 {
		rows = 1
	}
	for y0 := 0; y0 < h; y0 += rows {
		n := rows
		if y0+n > h {
			n = h - y0
		}
		data := make([]byte, w*n*4)
		for y := 0; y < n; y++ {
			src := img.Pix[(y0+y)*img.Stride : (y0+y)*img.Stride+w*4]
			dst := data[y*w*4 : (y+1)*w*4]
			for x := 0; x < w; x++ {
				r, g, b := src[x*4], src[x*4+1], src[x*4+2]
				if s.lsb {
					dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = b, g, r, 0
				} else {
					dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = 0, r, g, b
				}
			}
		}
		xproto.PutImage(s.conn, xproto.ImageFormatZPixmap, xproto.Drawable(pix), gc,
			uint16(w), uint16(n), 0, int16(y0), 0, s.depth, data)
	}
	xproto.FreeGC(s.conn, gc)
	win, err := xproto.NewWindowId(s.conn)
	if err != nil {
		return err
	}
	err = xproto.CreateWindowChecked(s.conn, s.depth, win, s.root, int16(r.Min.X), int16(r.Min.Y),
		uint16(w), uint16(h), 0, xproto.WindowClassInputOutput, s.visual,
		xproto.CwBackPixmap|xproto.CwOverrideRedirect, []uint32{uint32(pix), 1}).Check()
	if err != nil {
		return err
	}
	name := standbyWindowTitle
	xproto.ChangeProperty(s.conn, xproto.PropModeReplace, win, xproto.AtomWmName, xproto.AtomString, 8,
		uint32(len(name)), []byte(name))
	if err := xproto.MapWindowChecked(s.conn, win).Check(); err != nil {
		return err
	}
	s.standby, s.standbyPix, s.standbyRect, s.standbyGen = win, pix, r, gen
	return nil
}

// show puts the window for target ("live" | "replay" | "standby") on top of
// rect and reports which windows exist. Safe to call often: it only raises
// when something else is on top.
func (s *xScreen) show(display, target, liveTitle, replayTitle string, rect image.Rectangle) (liveWin, replayWin bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.connect(display); err != nil {
		return false, false, err
	}
	if err := s.ensureStandby(rect); err != nil {
		s.reset()
		return false, false, err
	}
	ws, names, err := s.stack()
	if err != nil {
		s.reset()
		return false, false, err
	}
	var want xproto.Window
	for i, n := range names {
		switch n {
		case liveTitle:
			liveWin = true
			if target == "live" {
				want = ws[i]
			}
		case replayTitle:
			replayWin = true
			if target == "replay" {
				want = ws[i]
			}
		}
	}
	if target == "standby" || want == 0 {
		want = s.standby
	}
	if len(ws) > 0 && ws[len(ws)-1] != want {
		err = xproto.ConfigureWindowChecked(s.conn, want, xproto.ConfigWindowStackMode,
			[]uint32{xproto.StackModeAbove}).Check()
		if err != nil {
			s.reset()
		}
	}
	return liveWin, replayWin, err
}

func screenShow(display, target, liveTitle, replayTitle string, rect image.Rectangle) (bool, bool, error) {
	return xs.show(display, target, liveTitle, replayTitle, rect)
}

// place moves the windows named in at to their positions (camera angles).
// Xvfb has no window manager: a top-level window's position is what we set.
func (s *xScreen) place(display string, at map[string]image.Point) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.connect(display); err != nil {
		return err
	}
	ws, names, err := s.stack()
	if err != nil {
		s.reset()
		return err
	}
	for i, n := range names {
		p, ok := at[n]
		if !ok {
			continue
		}
		g, err := xproto.GetGeometry(s.conn, xproto.Drawable(ws[i])).Reply()
		if err != nil || (int(g.X) == p.X && int(g.Y) == p.Y) {
			continue
		}
		if err := xproto.ConfigureWindowChecked(s.conn, ws[i], xproto.ConfigWindowX|xproto.ConfigWindowY,
			[]uint32{uint32(int32(p.X)), uint32(int32(p.Y))}).Check(); err != nil {
			s.reset()
			return err
		}
	}
	return nil
}

func screenPlace(display string, at map[string]image.Point) error { return xs.place(display, at) }

// screenSize: the X screen's size (0, 0 before the first connection).
func screenSize() (int, int) {
	xs.mu.Lock()
	defer xs.mu.Unlock()
	if xs.conn == nil && os.Getenv("DISPLAY") != "" {
		_ = xs.connect(os.Getenv("DISPLAY"))
	}
	return xs.sw, xs.sh
}

const screenSupported = true
