//go:build darwin || linux

package hostruntimecmd

import (
	"os"
	"testing"
)

// The direct root child (pb already root, no sudo to reset the environment) must not run with the enrolled user's
// HOME, USER or LOGNAME, and must not change them in pb itself.
func TestPrivilegedInstallDirectRootChildOverridesInheritedUserHome(t *testing.T) {
	t.Setenv("HOME", "/enrolled-home")
	t.Setenv("USER", "enrolled")
	t.Setenv("LOGNAME", "enrolled")
	command := privilegedInstallCommand(t.Context(), 0, "/var/root", "501", "/bin/sh", "-c", `printf '%s\n' "$HOME" "$USER" "$LOGNAME" "$PATH"`)
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(output) != "/var/root\nroot\nroot\n/usr/sbin:/usr/bin:/sbin:/bin\n" {
		t.Fatalf("unexpected child identity: %q", output)
	}
	if os.Getenv("HOME") != "/enrolled-home" || os.Getenv("USER") != "enrolled" || os.Getenv("LOGNAME") != "enrolled" {
		t.Fatal("privileged child changed parent identity")
	}
}
