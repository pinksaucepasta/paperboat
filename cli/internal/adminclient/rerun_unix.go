//go:build !windows

package adminclient

import (
	"context"
	"errors"
	"os"
	"os/exec"
)

// promptAvailable: sudo asks on the terminal itself (a test seam; Windows checks its window station).
var promptAvailable = func() bool { return true }

// rerunElevated runs `sudo -- <abs pb> args...` attached to this terminal and returns its exit code.
func rerunElevated(ctx context.Context, executable string, args []string) (int, error) {
	sudo, err := lookPath("sudo")
	if err != nil {
		return -1, err
	}
	command := exec.CommandContext(ctx, sudo, append([]string{"--", executable}, args...)...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = command.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}
