package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/andreykaipov/goobs/api/requests/inputs"
	"github.com/andreykaipov/goobs/api/requests/sceneitems"
	"github.com/andreykaipov/goobs/api/requests/scenes"
	"github.com/andreykaipov/goobs/api/requests/sources"
)

// TestObsPipLive runs against a real OBS (obs-websocket without auth):
//
//	WTV_OBS_ADDR=127.0.0.1:4455 WTV_OBS_WINDOWS="x,y,w,h;x,y,w,h;x,y,w,h" go test -run TestObsPipLive -v
//
// It builds Live, Live 2, Live 3 (one X window capture each, an overlay-like
// browser stand-in on top of Live) like a user would, then lets the agent put
// angles in and out as picture in picture. Screenshots go to WTV_OBS_SHOTS.
func TestObsPipLive(t *testing.T) {
	addr := os.Getenv("WTV_OBS_ADDR")
	if addr == "" {
		t.Skip("WTV_OBS_ADDR not set")
	}
	oldCfg := cfg
	defer func() { cfg = oldCfg }()
	cfg.ObsAddr, cfg.ObsPassword, cfg.SceneLive, cfg.SceneAngles = addr, "", "Live", nil
	ang.Lock()
	ang.cfg = anglesConfig{Count: 3, Pip: true, PipCorner: "br", PipSize: 30}
	ang.program, ang.pip = 1, 0
	ang.Unlock()

	c, err := obsClient()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Disconnect()
	wins := strings.Split(os.Getenv("WTV_OBS_WINDOWS"), ";")
	for i, sc := range []string{"Live", "Live 2", "Live 3"} {
		name := sc
		_, _ = c.Scenes.CreateScene(&scenes.CreateSceneParams{SceneName: &name})
		in := []string{"WolfTV-1", "WolfTV-A2", "WolfTV-A3"}[i] + " capture"
		// screen capture cropped to the window (x,y,w,h); OBS builds without
		// xcomposite only have xshm_input
		var x, y, w, h float64
		fmt.Sscanf(wins[i], "%f,%f,%f,%f", &x, &y, &w, &h)
		kind := "xshm_input"
		r, err := c.Inputs.CreateInput(&inputs.CreateInputParams{SceneName: &name, InputName: &in, InputKind: &kind,
			InputSettings: map[string]any{"screen": 0}})
		if err != nil {
			continue // exists already
		}
		items, _ := sceneItemList(c, name)
		for _, it := range items {
			if it.SceneItemID == r.SceneItemId {
				tr := it.SceneItemTransform
				tr.CropLeft, tr.CropTop, tr.CropRight, tr.CropBottom = x, y, 1920-x-w, 1080-y-h
				tr.BoundsType, tr.BoundsWidth, tr.BoundsHeight, tr.BoundsAlignment = "OBS_BOUNDS_SCALE_INNER", 1920, 1080, 0
				id := it.SceneItemID
				if _, err := c.SceneItems.SetSceneItemTransform(&sceneitems.SetSceneItemTransformParams{SceneName: &name, SceneItemId: &id, SceneItemTransform: &tr}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	live, ov, ok := "Live", "Overlay", "color_source_v3"
	_, _ = c.Inputs.CreateInput(&inputs.CreateInputParams{SceneName: &live, InputName: &ov, InputKind: &ok,
		InputSettings: map[string]any{"width": 400, "height": 60, "color": 0xff00ff00}})
	shot := func(scene, file string) {
		dir := os.Getenv("WTV_OBS_SHOTS")
		if dir == "" {
			return
		}
		time.Sleep(1500 * time.Millisecond) // a fresh capture needs a few frames
		f, w := "jpg", 960.0
		r, err := c.Sources.GetSourceScreenshot(&sources.GetSourceScreenshotParams{SourceName: &scene, ImageFormat: &f, ImageWidth: &w})
		if err != nil {
			t.Log("screenshot:", err)
			return
		}
		b, _ := base64.StdEncoding.DecodeString(r.ImageData[strings.IndexByte(r.ImageData, ',')+1:])
		_ = os.WriteFile(dir+"/"+file, b, 0644)
	}
	state := func(scene string) map[string]bool {
		items, err := sceneItemList(c, scene)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, it := range items {
			m[it.SourceName] = it.SceneItemEnabled
		}
		return m
	}

	set := func(prog, pip int) {
		ang.Lock()
		ang.program, ang.pip = prog, pip
		ang.Unlock()
		if err := obsPipSync(); err != nil {
			t.Fatal(err)
		}
	}
	var wantCrop float64 // angle 2's crop in its own scene = its window's x
	fmt.Sscanf(wins[1], "%f,", &wantCrop)
	set(1, 2)
	if s := state("Live"); !s["WolfTV-A2 capture"] || !s["WolfTV-1 capture"] {
		t.Fatalf("pip 2 in Live: %v", s)
	}
	items, _ := sceneItemList(c, "Live")
	for _, it := range items {
		if it.SourceName == "WolfTV-A2 capture" {
			tr := it.SceneItemTransform
			t.Logf("pip item: index %d, pos %.0f,%.0f bounds %.0fx%.0f %s", it.SceneItemIndex, tr.PositionX, tr.PositionY, tr.BoundsWidth, tr.BoundsHeight, tr.BoundsType)
			if tr.BoundsWidth != 576 || tr.PositionX != 1920-576-30 || tr.CropLeft != wantCrop {
				t.Fatalf("pip place: %+v", tr)
			}
		}
		if it.SourceName == "Overlay" && it.SceneItemIndex != len(items)-1 {
			t.Fatalf("overlay no longer on top: %d of %d", it.SceneItemIndex, len(items))
		}
		if it.SourceName == "WolfTV-A2 capture" && it.SceneItemIndex != 1 {
			t.Fatalf("pip not right above the camera: %d", it.SceneItemIndex)
		}
	}
	shot("Live", "pip-live-a2.jpg")
	set(1, 3)
	if s := state("Live"); s["WolfTV-A2 capture"] || !s["WolfTV-A3 capture"] {
		t.Fatalf("pip 3 in Live: %v", s)
	}
	set(1, 0)
	if s := state("Live"); s["WolfTV-A2 capture"] || s["WolfTV-A3 capture"] || !s["WolfTV-1 capture"] {
		t.Fatalf("pip off in Live: %v", s)
	}
	set(2, 1) // angle 2 on air, angle 1 small
	if s := state("Live 2"); !s["WolfTV-1 capture"] || !s["WolfTV-A2 capture"] {
		t.Fatalf("pip 1 in Live 2: %v", s)
	}
	shot("Live 2", "pip-live2-a1.jpg")
	set(2, 1) // idempotent: no second item
	if items, _ := sceneItemList(c, "Live 2"); len(items) != 2 {
		t.Fatalf("Live 2 has %d items", len(items))
	}
	set(2, 0)
	if s := state("Live 2"); s["WolfTV-1 capture"] {
		t.Fatalf("pip off in Live 2: %v", s)
	}
}
