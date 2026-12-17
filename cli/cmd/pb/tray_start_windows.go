//go:build windows

package main

import (
	"os/exec"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// startMenuApp starts the menu bar app paperboatd just placed, in this account's session, so it shows without
// signing in again. Only from the unelevated pb (the one that asked for the administrator prompt): an app started
// elevated would act as the administrator. --login lets an account that turned Open at Login off keep it off.
func startMenuApp(off bool) {
	if windows.GetCurrentProcessToken().IsElevated() || !menuAppPlaced(off) {
		return
	}
	// hidden: Paperboat.exe is a GUI-subsystem app (-H=windowsgui), so it has no console window to hide.
	command := exec.Command(hostinstall.TrayExecutable(), "--login")
	if command.Start() == nil {
		_ = command.Process.Release()
	}
}
