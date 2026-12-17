//go:build linux || darwin || windows

package main

import (
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// menuAppPlaced waits (at most 15 s) for the menu bar app paperboatd places as it starts: the install returns once the
// service answers, which can be before the placement finished. False when it is turned off or cannot show here.
func menuAppPlaced(off bool) bool {
	if off || !hostinstall.TrayPossible() {
		return false
	}
	for deadline := time.Now().Add(15 * time.Second); ; {
		if _, err := os.Stat(hostinstall.TrayExecutable()); err == nil {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		//paperboat:allow-source-policy sleep owner=menubar reason=bounded-wait-for-app-placement
		time.Sleep(250 * time.Millisecond)
	}
}
