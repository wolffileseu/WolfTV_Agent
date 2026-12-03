package main

/* ------------------- picture in picture with OBS -------------------------
 *
 * Without OBS the agent draws the picture in picture into its own ffmpeg
 * stream (stream_ffmpeg.go). With OBS it puts it into the scene on air: the
 * window capture of the angle shown small (the first window/game/X capture
 * source of that angle's scene, e.g. "WolfTV-A2" in "Live 2") is added to the
 * on-air angle's scene as a second scene item (the same source, no copy),
 * placed in the configured corner and size, right above the scene's own
 * camera (below the overlay, logos and texts).
 * Hiding it only disables that item; it stays in the scene for next time.
 * Nothing to build by hand in OBS beyond one scene per angle.
 */

import (
	"image"
	"log"
	"strings"
	"sync"

	"github.com/andreykaipov/goobs"
	"github.com/andreykaipov/goobs/api/requests/config"
	"github.com/andreykaipov/goobs/api/requests/sceneitems"
	"github.com/andreykaipov/goobs/api/typedefs"
)

var obsPip struct {
	once sync.Once
	kick chan struct{}
	mu   sync.Mutex // one sync at a time
}

// obsPipKick asks the background loop to bring OBS in line (never blocks).
func obsPipKick() {
	if !obsOn() {
		return
	}
	obsPip.once.Do(func() {
		obsPip.kick = make(chan struct{}, 1)
		goGuarded("obs-pip", func() {
			for range obsPip.kick {
				if err := obsPipSync(); err != nil {
					log.Println("angles: picture in picture in OBS:", err)
				}
			}
		})
	})
	select {
	case obsPip.kick <- struct{}{}:
	default:
	}
}

// isCaptureKind: an OBS input kind that shows a window or screen (not audio,
// not a browser source). Pure (tested).
func isCaptureKind(kind string) bool {
	k := strings.ToLower(kind)
	for _, a := range []string{"wasapi", "pulse", "alsa", "jack", "coreaudio", "audio"} {
		if strings.Contains(k, a) {
			return false
		}
	}
	return strings.Contains(k, "window") || strings.Contains(k, "game_capture") ||
		k == "xcomposite_input" || k == "xshm_input" || k == "monitor_capture" ||
		strings.Contains(k, "screen_capture") || strings.Contains(k, "pipewire")
}

// captureItem: the angle's camera in its own scene -- the lowest (= the
// background) capture item; nil if there is none. Pure (tested).
func captureItem(items []*typedefs.SceneItem) *typedefs.SceneItem {
	var best *typedefs.SceneItem
	for _, it := range items {
		if it != nil && isCaptureKind(it.InputKind) && (best == nil || it.SceneItemIndex < best.SceneItemIndex) {
			best = it
		}
	}
	return best
}

func captureSource(items []*typedefs.SceneItem) string {
	if it := captureItem(items); it != nil {
		return it.SourceName
	}
	return ""
}

// pipIndex: where the picture in picture goes in the scene -- right above
// the scene's own camera (own), so the overlay, logos and texts stay on top.
// Pure (tested).
func pipIndex(items []*typedefs.SceneItem, self int, own string) int {
	base, cur := -1, -1
	for _, it := range items {
		if it == nil {
			continue
		}
		if it.SceneItemID == self {
			cur = it.SceneItemIndex
		} else if it.SourceName == own && isCaptureKind(it.InputKind) && (base < 0 || it.SceneItemIndex < base) {
			base = it.SceneItemIndex
		}
	}
	if base < 0 {
		return 0 // no own camera: at the bottom, below everything
	}
	if cur >= 0 && cur <= base {
		return base // moving up: the camera slides down by one
	}
	return base + 1
}

func sceneItemList(c *goobs.Client, scene string) ([]*typedefs.SceneItem, error) {
	r, err := c.SceneItems.GetSceneItemList(&sceneitems.GetSceneItemListParams{SceneName: &scene})
	if err != nil {
		return nil, err
	}
	return r.SceneItems, nil
}

// obsPipSync shows the angle meant for picture in picture in the scene on air
// and hides every other angle's picture there.
func obsPipSync() error {
	if !obsOn() {
		return nil
	}
	obsPip.mu.Lock()
	defer obsPip.mu.Unlock()
	prog, pip, n, c := angleView()
	if prog < 1 {
		prog = 1
	}
	cl, err := obsClient()
	if err != nil {
		return err
	}
	defer cl.Disconnect()

	scene := angleScene(prog)
	items, err := sceneItemList(cl, scene)
	if err != nil {
		return err
	}
	own := captureSource(items)
	src := map[int]string{}               // angle -> its camera source
	crop := map[int]*typedefs.SceneItem{} // angle -> its camera item (crop)
	for k := 1; k <= 4; k++ {
		if k == prog {
			continue
		}
		its, err := sceneItemList(cl, angleScene(k))
		if err != nil {
			continue // no scene for that angle
		}
		if it := captureItem(its); it != nil && it.SourceName != own {
			src[k], crop[k] = it.SourceName, it
		}
	}
	want := ""
	if pip > 0 && pip <= n {
		want = src[pip]
		if want == "" {
			return errStr("scene " + angleScene(pip) + " has no window capture to show small")
		}
	}

	found := 0
	for _, it := range items {
		mine := false
		for _, s := range src {
			if it.SourceName == s {
				mine = true
			}
		}
		if !mine {
			continue
		}
		on := it.SourceName == want && found == 0
		if on {
			found = it.SceneItemID
			if err := obsPipPlace(cl, scene, it, items, c, crop[pip], own); err != nil {
				return err
			}
		}
		if it.SceneItemEnabled != on {
			id, en := it.SceneItemID, on
			if _, err := cl.SceneItems.SetSceneItemEnabled(&sceneitems.SetSceneItemEnabledParams{
				SceneName: &scene, SceneItemId: &id, SceneItemEnabled: &en}); err != nil {
				return err
			}
		}
	}
	if want == "" || found != 0 {
		return nil
	}
	// first time this angle is shown small in this scene: add it
	off := false
	r, err := cl.SceneItems.CreateSceneItem(&sceneitems.CreateSceneItemParams{
		SceneName: &scene, SourceName: &want, SceneItemEnabled: &off})
	if err != nil {
		return err
	}
	items, err = sceneItemList(cl, scene)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.SceneItemID == r.SceneItemId {
			if err := obsPipPlace(cl, scene, it, items, c, crop[pip], own); err != nil {
				return err
			}
		}
	}
	id, on := r.SceneItemId, true
	_, err = cl.SceneItems.SetSceneItemEnabled(&sceneitems.SetSceneItemEnabledParams{
		SceneName: &scene, SceneItemId: &id, SceneItemEnabled: &on})
	if err == nil {
		log.Printf("angles: picture in picture: %q added to OBS scene %q", want, scene)
	}
	return err
}

// obsPipPlace sizes and moves the item into the pip corner and below the overlay.
// The crop comes from the angle's own scene, so a cropped capture looks the
// same small.
func obsPipPlace(cl *goobs.Client, scene string, it *typedefs.SceneItem, items []*typedefs.SceneItem, c anglesConfig, from *typedefs.SceneItem, own string) error {
	w, h := 1920, 1080
	if v, err := cl.Config.GetVideoSettings(&config.GetVideoSettingsParams{}); err == nil && v.BaseWidth > 0 && v.BaseHeight > 0 {
		w, h = int(v.BaseWidth), int(v.BaseHeight)
	}
	p := pipLayout(image.Point{}, w, h, c.PipSize, c.PipCorner)
	t := it.SceneItemTransform
	t.PositionX, t.PositionY = float64(p.PX), float64(p.PY)
	t.Alignment = 5 // top left
	t.BoundsType = "OBS_BOUNDS_SCALE_INNER"
	t.BoundsAlignment = 0
	t.BoundsWidth, t.BoundsHeight = float64(p.PW), float64(p.PH)
	t.Rotation = 0
	if from != nil {
		f := from.SceneItemTransform
		t.CropLeft, t.CropRight, t.CropTop, t.CropBottom = f.CropLeft, f.CropRight, f.CropTop, f.CropBottom
	}
	if t.ScaleX == 0 || t.ScaleY == 0 {
		t.ScaleX, t.ScaleY = 1, 1
	}
	id := it.SceneItemID
	if _, err := cl.SceneItems.SetSceneItemTransform(&sceneitems.SetSceneItemTransformParams{
		SceneName: &scene, SceneItemId: &id, SceneItemTransform: &t}); err != nil {
		return err
	}
	if want := pipIndex(items, id, own); want != it.SceneItemIndex {
		if _, err := cl.SceneItems.SetSceneItemIndex(&sceneitems.SetSceneItemIndexParams{
			SceneName: &scene, SceneItemId: &id, SceneItemIndex: &want}); err != nil {
			return err
		}
	}
	return nil
}
