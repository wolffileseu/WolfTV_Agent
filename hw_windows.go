//go:build windows

package main

import (
	"strings"
	"time"
)

// listGPUs asks WMI for the video controllers.
func listGPUs() []gpuInfo {
	b, err := runBounded(15*time.Second, "powershell", "-NoProfile", "-NonInteractive", "-Command",
		"(Get-CimInstance Win32_VideoController).Name")
	if err != nil && len(b) == 0 {
		return nil
	}
	var out []gpuInfo
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, gpuInfo{Vendor: vendorFromName(l), Name: l})
		}
	}
	return out
}
