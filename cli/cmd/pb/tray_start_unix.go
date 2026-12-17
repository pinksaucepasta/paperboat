//go:build linux || darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// startMenuApp starts the menu bar app paperboatd just placed, in this account's desktop session, so it shows
// without a new login. Only from the account's own session (not root, not over SSH without a display); --login lets
// an account that turned Open at Login off keep it off. paperboatd places the app as it starts, which the install
// waited for.
func startMenuApp() {
	executable := hostinstall.TrayExecutable()
	if os.Geteuid() == 0 || !exists(executable) {
		return
	}
	var command *exec.Cmd
	if runtime.GOOS == "darwin" {
		if consoleOwner() != os.Getuid() {
			return
		}
		command = exec.Command("/usr/bin/open", "-g", "-a", filepath.Dir(filepath.Dir(filepath.Dir(executable))), "--args", "--login")
	} else {
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		command = exec.Command(executable, "--login")
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if command.Start() == nil {
		_ = command.Process.Release()
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// consoleOwner is the account at the Mac's screen.
func consoleOwner() int {
	info, err := os.Stat("/dev/console")
	if err != nil {
		return -1
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(stat.Uid)
	}
	return -1
}
