package main

import (
	"testing"

	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// testRuntimeRoot moves this test's machine state under base and returns the runtime state root pb reads there,
// base/user/runtime (not created). Root takes no state location from PAPERBOAT_RUNTIME_STATE_ROOT
// (statedir.UserOverride): without this the root test run (tools/cli-root-tests.sh) shares one state directory
// across every test. Root and a login user read the same per-test directory.
func testRuntimeRoot(t *testing.T, base string) string {
	t.Helper()
	t.Setenv(helperconfig.RuntimeRootEnv, "")
	t.Cleanup(statedir.SetBaseForTest(base, ""))
	return statedir.RuntimeDir()
}
