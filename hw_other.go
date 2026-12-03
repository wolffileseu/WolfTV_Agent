//go:build !linux && !windows

package main

func listGPUs() []gpuInfo { return nil }
