//go:build !linux

package main

import "fmt"

// runSetup: the headless installer is Linux-only; Windows uses the installer
// script in deploy/ and the guide.
func runSetup(args []string) int {
	fmt.Println("wolftv-agent setup is for Linux servers. On Windows follow the guide: https://wolffileseu.github.io/WolfTV/")
	return 2
}
