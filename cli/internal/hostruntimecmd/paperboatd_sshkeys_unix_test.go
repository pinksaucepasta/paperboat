//go:build !windows

package hostruntimecmd

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// trustedRootForTest lets statedir trust root/ files owned by the test user (user mode), as paperboatd trusts its own.
func trustedRootForTest(t *testing.T) {
	t.Setenv(usermode.Env, "1")
}
