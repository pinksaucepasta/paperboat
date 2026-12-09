//go:build !windows

package rootupdate

import (
	"path/filepath"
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
	base := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(base, filepath.Join(base, "run")))
}
