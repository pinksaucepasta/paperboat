//go:build windows

package main

import (
	"os"
	"os/exec"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// startMenuApp starts the menu bar app paperboatd just placed, in this account's session, so it shows without
// signing in again. Only from the unelevated pb (the one that asked for the administrator prompt): an app started
// elevated would act as the administrator. --login lets an account that turned Open at Login off keep it off.
func startMenuApp() {
	executable := hostinstall.TrayExecutable()
	if windows.GetCurrentProcessToken().IsElevated() {
		return
	}
	if _, err := os.Stat(executable); err != nil {
		return
	}
	command := exec.Command(executable, "--login")
	if command.Start() == nil {
		_ = command.Process.Release()
	}
}
