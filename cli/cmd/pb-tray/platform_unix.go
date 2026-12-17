//go:build linux || darwin

package main

import (
	"log"
	"os"
	"os/exec"
	"runtime"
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

// relaunch replaces this process with the (newly installed) app binary.
func relaunch() {
	executable, err := os.Executable()
	if err == nil {
		err = syscall.Exec(executable, []string{executable}, os.Environ())
	}
	log.Printf("Paperboat menu: start the new version: %v", err)
}
