//go:build !windows

package hostruntimecmd

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// privilegedPipeWaitDelay bounds Run after its context ends: a killed sudo's root child can keep our pipes open.
// Run then returns exec.ErrWaitDelay also after a clean exit whose child kept a pipe; callers treat that as success.
const privilegedPipeWaitDelay = 5 * time.Second

// sudoCommand starts /usr/bin/sudo with sudoHome's flags first (none on Linux). As root it runs the
// command after "--" directly: root needs no sudo, and minimal container images have none.
func sudoCommand(ctx context.Context, args ...string) *exec.Cmd {
	if runningAsRoot() && len(args) > 1 && args[0] == "--" {
		return exec.CommandContext(ctx, args[1], args[2:]...)
	}
	return exec.CommandContext(ctx, sudoExecutable, append(sudoHome(), args...)...)
}

var runningAsRoot = func() bool { return os.Geteuid() == 0 }

// sudoWithoutPrompt reports whether sudo would run now without asking for a password.
func sudoWithoutPrompt(ctx context.Context) bool {
	if runningAsRoot() {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return sudoCommand(ctx, "-n", "true").Run() == nil
}

// sudoVerifyCommand is `sudo -v` without sudoHome's flags: macOS sudo refuses -H with -v (it prints its usage and
// exits 1), which left the install step a plain line with no spinner (G-33 macOS #3: 10.7 s of silence).
func sudoVerifyCommand(ctx context.Context) *exec.Cmd {
	return exec.CommandContext(ctx, sudoExecutable, "-v")
}

// authorizeSudoForStep asks for the sudo password up front, on its own clean "Password:" line, so a live step can
// then spin through the privileged command without drawing over the prompt. It reports whether sudo now runs
// without a prompt; false (no terminal, declined) leaves the caller's step as a plain line.
func authorizeSudoForStep(ctx context.Context) bool {
	if sudoWithoutPrompt(ctx) {
		return true
	}
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	_ = tty.Close()
	command := sudoVerifyCommand(ctx)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stderr, os.Stderr
	if command.Run() != nil {
		return false
	}
	return sudoWithoutPrompt(ctx)
}

func authorizeAdministratorForStep(ctx context.Context) bool { return authorizeSudoForStep(ctx) }
