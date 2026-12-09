//go:build linux

package main

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

const doctorSystemdRuntime = "/run/systemd/system"

// guardUnitPath is the system machine guard's unit; pb install writes it.
var guardUnitPath = "/etc/systemd/system/paperboat-machineguard.service"

// doctorGuardNotExpected is the foreground container mode: started by its supervisor, or a computer without systemd
// that never had the system machine guard installed (pb doctor run with docker exec has no supervisor environment).
func doctorGuardNotExpected() bool {
	if hostruntimecmd.InContainerMode() { // docker exec has no supervisor env
		return os.Geteuid() != 0 // as root, pb daemon --foreground runs the guard in container mode
	}
	if _, err := os.Stat(doctorSystemdRuntime); err == nil {
		return false
	}
	_, err := os.Lstat(guardUnitPath)
	return os.IsNotExist(err)
}
