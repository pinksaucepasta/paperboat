package machineguard

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// A test binary with a test root gets its own guard socket, one per root, so no test dials or replaces an installed
// guard; without one it is the real socket. Mutation that fails it: DefaultSocket ignoring localtestroot.
func TestDefaultSocketIsPrivateToATestRoot(t *testing.T) {
	if defaultSocket == "" {
		t.Skip("no machine guard on this system")
	}
	t.Setenv(localtestroot.EnvName, "")
	if got := DefaultSocket(); got != defaultSocket {
		t.Fatalf("DefaultSocket without a test root = %q, want %q", got, defaultSocket)
	}
	t.Setenv(localtestroot.EnvName, t.TempDir())
	first := DefaultSocket()
	t.Setenv(localtestroot.EnvName, t.TempDir())
	if first == defaultSocket || DefaultSocket() == first {
		t.Fatalf("DefaultSocket with test roots = %q, %q", first, DefaultSocket())
	}
}
