//go:build linux || darwin

package hostinstall

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// A user-mode install (a container run with --user) is uninstalled as its own account with neither
// root nor sudo; an ordinary account outside user mode is still refused before anything is touched.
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
