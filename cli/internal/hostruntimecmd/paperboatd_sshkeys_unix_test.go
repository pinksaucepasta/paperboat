//go:build !windows

package hostruntimecmd

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// otherLoginUserForTest is an account set-user accepts whoever runs the test, root included: never root, never the
// test record's uid 1000.
func otherLoginUserForTest(*testing.T) string { return "nobody" }

// trustedRootForTest lets statedir trust root/ files owned by the test user (user mode), as paperboatd trusts its own.
func trustedRootForTest(t *testing.T) {
	t.Setenv(usermode.Env, "1")
}
