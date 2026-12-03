package main

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	"github.com/andreykaipov/goobs/api/requests/sources"
)

// GET /preview -> a JPEG snapshot of what is on air, so the panel can show
// it. Auth-gated like everything else.
//
// With OBS: obs-websocket's screenshot of the current program scene. Without
// OBS: screenPreview (preview_screen.go) grabs the agent's own picture.
func handlePreview(w http.ResponseWriter, r *http.Request) {
	if !auth(w, r) {
		return
	}
	angle, _ := strconv.Atoi(r.URL.Query().Get("angle"))
	obs, err := obsClient()
	if err == errOBSOff {
		if angle > 0 && angle != angleProgram() {
			anglePreview(w, r, angle) // a camera angle that is not on air
			return
		}
		screenPreview(w, r) // no OBS: a still of the agent's own picture
		return
	}
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "obs not reachable: " + err.Error()})
		return
	}
	defer obs.Disconnect()

	scene := currentScene()
	if angle > 0 && angle <= anglesCount() {
		scene = angleScene(angle) // one camera angle's scene, on air or not
	}
	if scene == "" {
		writeJSON(w, 503, map[string]string{"error": "no current OBS scene"})
		return
	}

	res, err := obs.Sources.GetSourceScreenshot(sources.NewGetSourceScreenshotParams().
		WithSourceName(scene).
		WithImageFormat("jpg").
		WithImageWidth(960))
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": "screenshot failed: " + err.Error()})
		return
	}

	// ImageData is a data URI: "data:image/jpeg;base64,<...>"; keep the payload.
	data := res.ImageData
	if i := strings.Index(data, ","); i >= 0 {
		data = data[i+1:]
	}
	raw, derr := base64.StdEncoding.DecodeString(data)
	if derr != nil {
		writeJSON(w, 502, map[string]string{"error": "bad image data from obs"})
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = w.Write(raw)
}
