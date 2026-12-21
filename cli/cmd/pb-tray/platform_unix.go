//go:build linux || darwin

package main

import (
	"context"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// pbPath is the installed pb the feed runs: the service's binary, not a PATH lookup a user could redirect.
func pbPath() (string, error) {
	if runtime.GOOS == "darwin" {
		return service.PaperboatdDarwinBinary, nil
	}
	return service.PaperboatdLinuxBinary, nil
}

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

// relaunch starts the (newly installed) app binary in place of this process. On macOS a new instance is opened through
// Launch Services and this one exits, as Sparkle relaunches: syscall.Exec from the running app hung for good on a real Mac
// (Go's exec waits until every preemption signal it sent was received, and in the Cocoa app one never was). `open` is
// waited for: launchd ends the rest of the login item's process group when this process exits. Linux replaces this
// process.
func relaunch() {
	executable, err := os.Executable()
	if err == nil {
		// Linux names a replaced binary "<path> (deleted)"; the new one is at the path.
		executable = strings.TrimSuffix(executable, " (deleted)")
		argv := relaunchArgs(runtime.GOOS, executable)
		if runtime.GOOS == "darwin" {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err = exec.CommandContext(ctx, argv[0], argv[1:]...).Run(); err == nil {
				return
			}
		} else {
			err = syscall.Exec(argv[0], argv, os.Environ())
		}
	}
	log.Printf("Paperboat menu: start the new version: %v", err)
}

// relaunchArgs is the command relaunch runs: on macOS `open` of the app bundle as a new instance (-n: this one still
// runs), in the background (-g) as pb install starts it.
func relaunchArgs(goos, executable string) []string {
	if goos == "darwin" {
		bundle := filepath.Dir(filepath.Dir(filepath.Dir(executable))) // Paperboat.app/Contents/MacOS/Paperboat
		return []string{"/usr/bin/open", "-n", "-g", "-a", bundle, "--args", "-updated"}
	}
	return []string{executable, "-updated"}
}
