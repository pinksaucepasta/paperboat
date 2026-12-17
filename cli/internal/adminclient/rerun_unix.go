//go:build !windows

package adminclient

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// promptAvailable: sudo asks on the terminal itself (a test seam; Windows checks its window station).
var promptAvailable = func() bool { return true }

// sudoNeedsNoPassword reports whether sudo runs now without asking (a test seam).
var sudoNeedsNoPassword = func(ctx context.Context) bool {
	sudo, err := lookPath("sudo")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, sudo, "-n", "true").Run() == nil
}

// rerunElevated runs `sudo [sudoFlags] -- <abs pb> args...` attached to this terminal and returns its exit code.
func rerunElevated(ctx context.Context, executable string, args []string) (int, error) {
	sudo, err := lookPath("sudo")
	if err != nil {
		return -1, err
	}
	command := exec.CommandContext(ctx, sudo, append(append(sudoFlags(), "--", executable), args...)...)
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
