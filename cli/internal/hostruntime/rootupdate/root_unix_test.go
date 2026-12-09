//go:build !windows

package rootupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// testRoot points statedir at a fresh directory. Unix tests run in user mode, where statedir trusts files owned by
// the test user.
func testRoot(t *testing.T) {
	t.Helper()
	t.Setenv(usermode.Env, "1")
	if !usermode.Enabled() {
		t.Skip("needs a non-root test user")
	}
	base := tempDir(t)
	t.Cleanup(statedir.SetBaseForTest(base, filepath.Join(base, "run")))
}

// folderSecurity is what a login user's access to dir hangs on: its mode and owner.
func folderSecurity(t *testing.T, dir string) string {
	t.Helper()
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%v uid %d", info.Mode(), info.Sys().(*syscall.Stat_t).Uid)
}
