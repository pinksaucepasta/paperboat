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

// recipeSudoWithoutPassword reports whether the recipe bind's sudo re-run would start now without asking: the same
// request (its flags included, which a sudoers rule without SETENV refuses) on `true` (a test seam).
var recipeSudoWithoutPassword = func(ctx context.Context) bool {
	sudo, err := lookPath("sudo")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, sudo, append(append([]string{"-n"}, recipeSudoFlags()...), "true")...).Run() == nil
}

// rerunElevated runs `sudo -- <abs pb> args...` attached to this terminal and returns its exit code.
func rerunElevated(ctx context.Context, executable string, args []string) (int, error) {
	return runSudo(ctx, nil, executable, args)
}

// rerunRecipe is a recipe bind's re-run: PB_RECIPE kept, and -n when nobody is there to answer a prompt.
func rerunRecipe(ctx context.Context, executable string, args []string, unattended bool) (int, error) {
	flags := recipeSudoFlags()
	if unattended {
		flags = append([]string{"-n"}, flags...)
	}
	return runSudo(ctx, flags, executable, args)
}

func runSudo(ctx context.Context, flags []string, executable string, args []string) (int, error) {
	sudo, err := lookPath("sudo")
	if err != nil {
		return -1, err
	}
	command := exec.CommandContext(ctx, sudo, append(append(flags, "--", executable), args...)...)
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
