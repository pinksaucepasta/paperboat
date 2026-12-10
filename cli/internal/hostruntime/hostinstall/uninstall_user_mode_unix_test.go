//go:build linux || darwin

package hostinstall

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// golden G-07 debian, non-root installs: `pb uninstall` as the user asked sudo (absent on stock debian) to purge a
// system runtime, failed with "Could not remove /usr/bin/sudo", and kept the binary and the user's state. In the one
// service a non-root install is a user-mode one (a container run with --user): Uninstall, which `pb __runtime purge`
// (runPurge) runs, removes it as its own account with neither root nor sudo, and still refuses an ordinary account
// outside user mode before touching anything.
func TestPurgeOfAUserModeInstallNeedsNoSudo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("user mode is off for root")
	}
	h, commands := testHost(t, "linux")
	installed(t, h)
	*commands = nil
	previous := newUnixHost
	newUnixHost = func() unixHost { return h }
	t.Cleanup(func() { newUnixHost = previous })
	t.Setenv("PATH", t.TempDir()) // no sudo anywhere

	t.Setenv(usermode.Env, "")
	if err := Uninstall(t.Context()); !errors.Is(err, ErrNotPrivileged) {
		t.Fatalf("an ordinary account outside user mode: want ErrNotPrivileged, got %v", err)
	}
	if _, err := os.Lstat(h.binary); err != nil || len(*commands) != 0 {
		t.Fatalf("a refused uninstall changed the machine: %v, commands %q", err, *commands)
	}

	t.Setenv(usermode.Env, "1")
	if err := Uninstall(t.Context()); err != nil {
		t.Fatalf("user-mode uninstall: %v", err)
	}
	if _, err := os.Lstat(h.binary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("user-mode uninstall left %s: %v", h.binary, err)
	}
	for _, command := range *commands {
		if strings.Contains(command, "sudo") {
			t.Fatalf("user-mode uninstall ran %q", command)
		}
	}
}
