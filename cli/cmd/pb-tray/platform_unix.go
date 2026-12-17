//go:build linux || darwin

package main

import (
	"log"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// pbPath is the installed pb the feed runs: the service's binary, not a PATH lookup a user could redirect.
func pbPath() (string, error) {
	if runtime.GOOS == "darwin" {
		return service.PaperboatdDarwinBinary, nil
	}
	return service.PaperboatdLinuxBinary, nil
}

func hideConsole(*exec.Cmd) {}

// quitOnSignal makes SIGTERM (uninstall stopping every copy) and SIGINT a clean Quit: exit status 0, so the macOS
// LaunchAgent (KeepAlive SuccessfulExit=false) does not start the app again.
func quitOnSignal(ui backend) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-signals
		ui.quit()
	}()
}

// relaunch replaces this process with the (newly installed) app binary.
func relaunch() {
	executable, err := os.Executable()
	if err == nil {
		// Linux names a replaced binary "<path> (deleted)"; the new one is at the path.
		executable = strings.TrimSuffix(executable, " (deleted)")
		err = syscall.Exec(executable, []string{executable, "-updated"}, os.Environ())
	}
	log.Printf("Paperboat menu: start the new version: %v", err)
}
