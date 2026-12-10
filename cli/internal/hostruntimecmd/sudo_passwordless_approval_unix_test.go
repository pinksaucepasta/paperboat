//go:build darwin || linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"
)

// A test VM (Ubuntu 24.04, passwordless sudo) failed `pb pair`: its sudoers has a stock `(ALL:ALL) ALL` rule before
// `NOPASSWD: ALL`, so `sudo -n true` works but `sudo -v` still demands a password. The step must not ask.
func TestApproveAdministratorSkipsApprovalWhenSudoIsPasswordless(t *testing.T) {
	directory := t.TempDir()
	fake, asked := filepath.Join(directory, "sudo"), filepath.Join(directory, "asked")
	script := "#!/bin/sh\nfor a; do [ \"$a\" = -n ] && exit 0; done\necho \"$@\" >> '" + asked + "'\necho 'sudo: a password is required' >&2\nexit 1\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	previous, previousRoot := sudoExecutable, runningAsRoot
	sudoExecutable, runningAsRoot = fake, func() bool { return false }
	t.Cleanup(func() { sudoExecutable, runningAsRoot = previous, previousRoot })
	if !authorizeSudoForStep(t.Context()) {
		t.Fatal("passwordless sudo must not require approval")
	}
	if body, err := os.ReadFile(asked); err == nil {
		t.Fatalf("sudo was asked for a password: %q", body)
	}
}
