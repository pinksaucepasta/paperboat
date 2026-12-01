package hostruntimecmd

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func TestBootstrapSSHFields(t *testing.T) {
	if user, port := bootstrapSSHFields(" tester ", 22); user != "tester" || port != 22 {
		t.Fatalf("SSH fields = %q/%d", user, port)
	}
	if user, port := bootstrapSSHFields("", 0); user != "" || port != 0 {
		t.Fatalf("optional SSH fields = %q/%d", user, port)
	}
}
func TestUnixBootstrapSSHFields(t *testing.T) {
	if user, port := unixBootstrapSSHFields("root"); user != "root" || port != 22 {
		t.Fatalf("SSH fields = %q/%d", user, port)
	}
}

// A root container supervisor (pb daemon --foreground) enrolls as its non-root runtime user with no systemd; its
// sshd listens on 22, so the registered SSH port must be 22, not the user-mode port (G-07 pb ssh never ready).
func TestUnixBootstrapSSHFieldsForegroundRuntimeUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root caller")
	}
	old := NoSystemd
	NoSystemd = func() bool { return true }
	t.Cleanup(func() { NoSystemd = old })
	t.Setenv(usermode.Env, "")
	if _, port := unixBootstrapSSHFields("paperboat"); port != 22 {
		t.Fatalf("foreground runtime user registered SSH port %d, want 22", port)
	}
	t.Setenv(usermode.Env, "1")
	if _, port := unixBootstrapSSHFields("pbuser"); port != usermode.UserSSHPort {
		t.Fatalf("user-mode container registered SSH port %d, want %d", port, usermode.UserSSHPort)
	}
	os.Unsetenv(usermode.Env)
	if _, port := unixBootstrapSSHFields("pbuser"); port != usermode.UserSSHPort {
		t.Fatalf("undeclared non-root caller without systemd registered SSH port %d, want %d", port, usermode.UserSSHPort)
	}
}

// A root pb daemon --foreground's enrollment (run as its runtime user, mode declared empty) never starts a
// per-user daemon and supervisor (G-07: "starting the Paperboat machine service for this user failed" at a stock
// container's first enrollment). A --user supervisor's and a plain non-root pairing's behaviour is unchanged.
func TestNoSystemdPairingStartsUserDaemonNotForStockContainer(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root caller")
	}
	t.Setenv(usermode.Env, "")
	if noSystemdPairingStartsUserDaemon() {
		t.Fatal("a stock container's enrollment would start a per-user daemon")
	}
	t.Setenv(usermode.Env, "1")
	if !noSystemdPairingStartsUserDaemon() {
		t.Fatal("a --user container's enrollment changed behaviour")
	}
	os.Unsetenv(usermode.Env)
	if !noSystemdPairingStartsUserDaemon() {
		t.Fatal("a non-root pb pair without a foreground supervisor must start its own daemon")
	}
}
