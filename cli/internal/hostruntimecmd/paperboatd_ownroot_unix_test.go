//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// rootStateForTest gives the test a state directory whose root/ files it may keep and read back: a non-root test runs
// in user mode, where they belong to its own account.
func rootStateForTest(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
	}
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
}
