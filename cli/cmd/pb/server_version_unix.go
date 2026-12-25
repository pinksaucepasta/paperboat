//go:build !windows

package main

import (
	"context"
	"os"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// startInstalledPB goes on as the installed pb, in this process. running is used where the service has no pb of its own: a
// container run with --user replaces the pb it runs.
func startInstalledPB(_ context.Context, running string, args []string) error {
	path := hostruntimecmd.InstalledBinary()
	if _, err := os.Stat(path); err != nil {
		path = running
	}
	return syscall.Exec(path, append([]string{os.Args[0]}, args...), os.Environ())
}
