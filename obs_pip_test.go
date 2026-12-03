package main

import (
	"testing"

	"github.com/andreykaipov/goobs/api/typedefs"
)

func TestObsPipHelpers(t *testing.T) {
	for kind, want := range map[string]bool{
		"window_capture": true, "game_capture": true, "xcomposite_input": true, "pipewire-screen-capture-source": true,
		"monitor_capture": true, "wasapi_input_capture": false, "pulse_input_capture": false, "browser_source": false,
		"image_source": false, "": false,
	} {
		if isCaptureKind(kind) != want {
			t.Errorf("isCaptureKind(%q) = %v", kind, !want)
		}
	}
	items := []*typedefs.SceneItem{
		{SceneItemID: 1, SceneItemIndex: 0, InputKind: "window_capture", SourceName: "WolfTV-1"},
		{SceneItemID: 2, SceneItemIndex: 1, InputKind: "wasapi_input_capture", SourceName: "CABLE Output"},
		{SceneItemID: 3, SceneItemIndex: 2, InputKind: "browser_source", SourceName: "Overlay"},
		{SceneItemID: 4, SceneItemIndex: 3, InputKind: "window_capture", SourceName: "WolfTV-A2"},
	}
	if s := captureSource(items); s != "WolfTV-1" {
		t.Fatalf("captureSource = %q", s)
	}
	// pip item 4 on top -> right above the camera (index 1), overlay etc. above it
	if i := pipIndex(items, 4, "WolfTV-1"); i != 1 {
		t.Fatalf("pipIndex from top = %d", i)
	}
	items[3].SceneItemIndex, items[1].SceneItemIndex, items[2].SceneItemIndex = 1, 2, 3
	if i := pipIndex(items, 4, "WolfTV-1"); i != 1 { // already there
		t.Fatalf("pipIndex in place = %d", i)
	}
	items[3].SceneItemIndex, items[0].SceneItemIndex = 0, 1
	if i := pipIndex(items, 4, "WolfTV-1"); i != 1 { // below the camera: moves up over it
		t.Fatalf("pipIndex from bottom = %d", i)
	}
	if i := pipIndex(items[1:3], 9, "WolfTV-1"); i != 0 { // no camera in the scene
		t.Fatalf("pipIndex no camera = %d", i)
	}
}
