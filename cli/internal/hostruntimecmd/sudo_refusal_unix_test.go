//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func refusingSudo(t *testing.T, diagnostic string) {
	t.Helper()
	fake := filepath.Join(t.TempDir(), "sudo")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho '"+diagnostic+"' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	previous, previousRoot := sudoExecutable, runningAsRoot
	sudoExecutable, runningAsRoot = fake, func() bool { return false }
	t.Cleanup(func() { sudoExecutable, runningAsRoot = previous, previousRoot })
}

func requireAdministratorFailure(t *testing.T, err error, step string) {
	t.Helper()
	var refused *AdministratorRequiredError
	text := ""
	if err != nil {
		text = err.Error()
	}
	if !errors.As(err, &refused) || refused.Step != step || !strings.Contains(text, "sudo") || !strings.Contains(text, step) ||
		!strings.Contains(text, "usermod") && !strings.Contains(text, "System Settings") || strings.Contains(text, "invalid result") {
		t.Fatalf("a sudo refusal must name the step %q, sudo and how to grant it: %v", step, err)
	}
}

func TestSudoRefusalNamesTheStepForEveryKindOfRefusal(t *testing.T) {
	failed := errors.New("exit status 1")
	for _, stderr := range []string{
		"sudo: a password is required",
		"sudo: a terminal is required to read the password; either use the -S option",
		"pbt2 is not in the sudoers file.",
		"Sorry, user pbt2 may not run sudo on host.",
		"sudo: 3 incorrect password attempts",
	} {
		requireAdministratorFailure(t, sudoRefusal("Doing the step", failed, stderr), "Doing the step")
	}
	missing := &exec.Error{Name: "/usr/bin/sudo", Err: exec.ErrNotFound}
	if err := sudoRefusal("Doing the step", &exec.Error{Name: "sudo", Err: os.ErrNotExist}, ""); err == nil || !strings.Contains(err.Error(), "sudo is not installed") {
		t.Fatalf("missing sudo binary: %v (%v)", err, missing)
	}
	// golden G-07 debian: the absolute /usr/bin/sudo that is not installed fails to start with a *fs.PathError, and
	// its path must not reach the message as a file the step failed to remove.
	absolute := sudoRefusal("Doing the step", &fs.PathError{Op: "fork/exec", Path: "/usr/bin/sudo", Err: syscall.ENOENT}, "")
	var pathErr *fs.PathError
	if absolute == nil || !strings.Contains(absolute.Error(), "sudo is not installed") || errors.As(absolute, &pathErr) {
		t.Fatalf("missing absolute sudo: %v", absolute)
	}
	requireAdministratorFailure(t, absolute, "Doing the step")
	if sudoRefusal("Doing the step", failed, "mkdir: cannot create directory: No space left on device") != nil || sudoRefusal("Doing the step", nil, "sudo: a password is required") != nil {
		t.Fatal("only a failed sudo is a refusal")
	}
}
