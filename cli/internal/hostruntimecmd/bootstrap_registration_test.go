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

// A --user container supervisor declares user mode for its enrollment: its sshd is on the user-mode port, as is an
// undeclared non-root pairing without systemd's.
func TestUnixBootstrapSSHFieldsUserMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root caller")
	}
	old := NoSystemd
	NoSystemd = func() bool { return true }
	t.Cleanup(func() { NoSystemd = old })
	t.Setenv(usermode.Env, "1")
	if _, port := unixBootstrapSSHFields("pbuser"); port != usermode.UserSSHPort {
		t.Fatalf("user-mode container registered SSH port %d, want %d", port, usermode.UserSSHPort)
	}
	os.Unsetenv(usermode.Env)
	if _, port := unixBootstrapSSHFields("pbuser"); port != usermode.UserSSHPort {
		t.Fatalf("undeclared non-root caller without systemd registered SSH port %d, want %d", port, usermode.UserSSHPort)
	}
}
