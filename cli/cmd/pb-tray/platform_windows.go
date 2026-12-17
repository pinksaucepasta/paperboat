//go:build windows

package main

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
)

// pbPath is the pb.exe installed next to this app (Program Files\Paperboat\bin).
func pbPath() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(executable), "pb.exe"), nil
}

// relaunch starts the newly installed app; this process then exits. The update moved this running copy aside
// (hostinstall placeTrayExecutable), so the new one is Paperboat.exe in the same folder, not os.Executable.
func relaunch() {
	executable, err := os.Executable()
	if err == nil {
		// hidden: Paperboat.exe is a GUI-subsystem app (-H=windowsgui), so it has no console window to hide.
		err = exec.Command(filepath.Join(filepath.Dir(executable), "Paperboat.exe"), "-updated").Start()
	}
	if err != nil {
		log.Printf("Paperboat menu: start the new version: %v", err)
	}
}

// quitOnSignal: Windows stops the app with WM_CLOSE (fyne.io/systray removes the icon) or by terminating it.
func quitOnSignal(backend) {}
