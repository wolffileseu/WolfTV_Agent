package main

/* Hardware detection for the stream: which GPUs the box has (NVIDIA, Intel,
 * AMD, none / virtual) and which H.264 encoders this ffmpeg can actually use
 * on it. "Can use" is tested, not guessed: each candidate encodes a few
 * frames once, the result is cached. Linux and Windows; the GPU list itself
 * comes from hw_<os>.go. */

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

type gpuInfo struct {
	Vendor string `json:"vendor"` // nvidia | intel | amd | virtual | other
	Name   string `json:"name"`
	Render string `json:"render,omitempty"` // Linux render node (/dev/dri/renderD128)
	Card   string `json:"card,omitempty"`   // Linux card node (/dev/dri/card0), VirtualGL's EGL device
}

type hwInfo struct {
	OS        string    `json:"os"`
	GPUs      []gpuInfo `json:"gpus"`
	Encoders  []string  `json:"encoders"`            // usable: x264 nvenc vaapi qsv amf
	VirtualGL string    `json:"virtualgl,omitempty"` // vglrun path (Linux GPU rendering)
	FFmpeg    string    `json:"ffmpeg,omitempty"`    // ffmpeg path, "" = not found
	Checked   int64     `json:"checked"`
}

var hwCache struct {
	sync.Mutex
	info *hwInfo
}

// realGPU is the first non-virtual GPU, nil if there is none.
func (h *hwInfo) realGPU() *gpuInfo {
	for i := range h.GPUs {
		if v := h.GPUs[i].Vendor; v == "nvidia" || v == "intel" || v == "amd" {
			return &h.GPUs[i]
		}
	}
	return nil
}

func (h *hwInfo) hasEncoder(e string) bool {
	for _, x := range h.Encoders {
		if x == e {
			return true
		}
	}
	return false
}

func ffmpegBin() string {
	p := cfg.FFmpegPath
	if p == "" {
		p = "ffmpeg"
	}
	if lp, err := exec.LookPath(p); err == nil {
		return lp
	}
	return ""
}

// detectHW returns the cached detection; refresh re-runs it (encoder tests
// take a few seconds).
func detectHW(refresh bool) *hwInfo {
	hwCache.Lock()
	defer hwCache.Unlock()
	if hwCache.info != nil && !refresh {
		return hwCache.info
	}
	h := &hwInfo{OS: runtime.GOOS, GPUs: listGPUs(), FFmpeg: ffmpegBin(), Checked: time.Now().Unix()}
	if runtime.GOOS == "linux" {
		if p, err := exec.LookPath("vglrun"); err == nil {
			h.VirtualGL = p
		}
	}
	if h.FFmpeg != "" {
		for _, e := range []string{"x264", "nvenc", "vaapi", "qsv", "amf"} {
			if encoderUsable(h, e) {
				h.Encoders = append(h.Encoders, e)
			}
		}
	}
	hwCache.info = h
	return h
}

// encoderTestArgs: a 10-frame synthetic encode with encoder e.
func encoderTestArgs(e, renderNode string) []string {
	in := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=black:s=320x240:r=30", "-frames:v", "10"}
	switch e {
	case "x264":
		return append(in, "-c:v", "libx264", "-preset", "ultrafast", "-f", "null", "-")
	case "nvenc":
		return append(in, "-c:v", "h264_nvenc", "-f", "null", "-")
	case "vaapi":
		return append([]string{"-vaapi_device", renderNode}, append(in, "-vf", "format=nv12,hwupload", "-c:v", "h264_vaapi", "-f", "null", "-")...)
	case "qsv":
		return append(in, "-c:v", "h264_qsv", "-pix_fmt", "nv12", "-f", "null", "-")
	case "amf":
		return append(in, "-c:v", "h264_amf", "-f", "null", "-")
	}
	return nil
}

func encoderUsable(h *hwInfo, e string) bool {
	render := ""
	switch e {
	case "nvenc":
		if !h.hasVendor("nvidia") {
			return false
		}
	case "vaapi":
		if runtime.GOOS != "linux" {
			return false
		}
		g := h.firstOf("intel", "amd")
		if g == nil || g.Render == "" {
			return false
		}
		render = g.Render
	case "qsv":
		if !h.hasVendor("intel") || runtime.GOOS != "windows" { // Linux: Intel goes through VAAPI
			return false
		}
	case "amf":
		if !h.hasVendor("amd") || runtime.GOOS != "windows" {
			return false
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, h.FFmpeg, encoderTestArgs(e, render)...)
	c.Stdin = nil
	return c.Run() == nil
}

func (h *hwInfo) hasVendor(v string) bool { return h.firstOf(v) != nil }

func (h *hwInfo) firstOf(vendors ...string) *gpuInfo {
	for i := range h.GPUs {
		for _, v := range vendors {
			if h.GPUs[i].Vendor == v {
				return &h.GPUs[i]
			}
		}
	}
	return nil
}

// vendorFromName maps a marketing name to a vendor (Windows, nvidia-smi).
func vendorFromName(n string) string {
	l := strings.ToLower(n)
	switch {
	case strings.Contains(l, "nvidia") || strings.Contains(l, "geforce") || strings.Contains(l, "quadro") || strings.Contains(l, "rtx"):
		return "nvidia"
	case strings.Contains(l, "intel"):
		return "intel"
	case strings.Contains(l, "amd") || strings.Contains(l, "radeon"):
		return "amd"
	case strings.Contains(l, "virtio") || strings.Contains(l, "vmware") || strings.Contains(l, "virtualbox") ||
		strings.Contains(l, "qxl") || strings.Contains(l, "basic display") || strings.Contains(l, "hyper-v") ||
		strings.Contains(l, "remote display") || strings.Contains(l, "parsec") || strings.Contains(l, "bochs"):
		return "virtual"
	}
	return "other"
}

// vendorFromPCI maps a PCI vendor id (Linux sysfs) to a vendor.
func vendorFromPCI(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "0x10de":
		return "nvidia"
	case "0x8086":
		return "intel"
	case "0x1002", "0x1022":
		return "amd"
	case "0x1af4", "0x15ad", "0x1234", "0x80ee", "0x1b36", "0x1414":
		return "virtual"
	}
	return "other"
}

func fileString(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func gpuNames(h *hwInfo) string {
	var n []string
	for _, g := range h.GPUs {
		n = append(n, g.Vendor+": "+g.Name)
	}
	if len(n) == 0 {
		return "(none)"
	}
	return "[" + strings.Join(n, "; ") + "]"
}
