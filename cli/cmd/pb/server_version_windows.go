//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// startInstalledPB goes on as the installed pb: Windows cannot replace a process, so this one waits and ends with its code.
func startInstalledPB(ctx context.Context, _ string, args []string) error {
	// user-console: the user's own pb login or pb pair goes on in the same terminal.
	command := exec.CommandContext(ctx, hostruntimecmd.InstalledBinary(), args...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return err
	}
	return adminclient.RerunExit{Code: command.ProcessState.ExitCode()}
}
