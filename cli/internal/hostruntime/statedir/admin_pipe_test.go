package statedir

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// A test binary with a test root gets its own admin pipe, one per root, so no test dials an installed paperboatd;
// without one it is paperboatd's real pipe. Mutation that fails it: AdminPipe ignoring localtestroot.
func TestAdminPipeIsPrivateToATestRoot(t *testing.T) {
	t.Setenv(localtestroot.EnvName, "")
	const production = `\\.\pipe\paperboat-admin`
	if got := AdminPipe(); got != production {
		t.Fatalf("AdminPipe without a test root = %q", got)
	}
	t.Setenv(localtestroot.EnvName, t.TempDir())
	first := AdminPipe()
	t.Setenv(localtestroot.EnvName, t.TempDir())
	if first == production || !strings.HasPrefix(first, production+"-test-") || AdminPipe() == first {
		t.Fatalf("AdminPipe with test roots = %q, %q", first, AdminPipe())
	}
}
