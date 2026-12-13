//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// ownRootFilesForTest lets a test that is not root keep root/ files: in user mode they belong to the test's own account.
func ownRootFilesForTest(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
	}
}
