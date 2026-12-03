//go:build linux

package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// listGPUs reads /sys/class/drm: one entry per render node, with its card
// node (VirtualGL's EGL device). NVIDIA without nvidia-drm has no render node:
// nvidia-smi fills in.
func listGPUs() []gpuInfo {
	var out []gpuInfo
	nodes, _ := filepath.Glob("/sys/class/drm/renderD*")
	sort.Strings(nodes)
	for _, n := range nodes {
		dev := filepath.Join(n, "device")
		g := gpuInfo{Vendor: vendorFromPCI(fileString(filepath.Join(dev, "vendor"))), Render: "/dev/dri/" + filepath.Base(n)}
		if cards, _ := filepath.Glob(filepath.Join(dev, "drm", "card*")); len(cards) > 0 {
			g.Card = "/dev/dri/" + filepath.Base(cards[0])
		}
		g.Name = gpuNameLinux(dev, g.Vendor)
		out = append(out, g)
	}
	if !hasVendorIn(out, "nvidia") {
		if _, err := os.Stat("/dev/nvidia0"); err == nil {
			if b, err := runBounded(10*time.Second, "nvidia-smi", "--query-gpu=name", "--format=csv,noheader"); err == nil {
				for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
					if l = strings.TrimSpace(l); l != "" {
						out = append(out, gpuInfo{Vendor: "nvidia", Name: l})
					}
				}
			}
		}
	}
	return out
}

func hasVendorIn(gs []gpuInfo, v string) bool {
	for _, g := range gs {
		if g.Vendor == v {
			return true
		}
	}
	return false
}

func gpuNameLinux(dev, vendor string) string {
	if s := fileString(filepath.Join(dev, "product_name")); s != "" {
		return s
	}
	if l, err := os.Readlink(filepath.Join(dev, "driver")); err == nil {
		return vendor + " (" + filepath.Base(l) + ", " + fileString(filepath.Join(dev, "device")) + ")"
	}
	return vendor
}
