package main

import (
	"path/filepath"
	"testing"

	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// testRuntimeRoot moves this test's machine state under base and returns the runtime state root pb reads there
// (not created). It used statedir.SetBaseForTest(base); the live test seam is the local root: statedir reads
// Base() as <root>/statedir, so the root is base's parent and RuntimeDir() is the directory returned here,
// which is what every caller and the code under test both read. Root takes no state location from
// PAPERBOAT_RUNTIME_STATE_ROOT (statedir.UserOverride, cleared above): without this the root test run
// (tools/cli-root-tests.sh) shares one state directory across every test. Root and a login user read the same
// per-test directory.
func testRuntimeRoot(t *testing.T, base string) string {
	t.Helper()
	t.Setenv(helperconfig.RuntimeRootEnv, "")
	t.Setenv(localtestroot.EnvName, filepath.Dir(base))
	// The run directory holds the daemon's sockets, whose paths must stay under the ~104-byte Unix limit: below
	// t.TempDir() (long on macOS) localapi.NewClient refused them and every command that builds its deps failed.
	t.Cleanup(statedir.SetBaseForTest("", shorttemp.Dir(t)))
	return statedir.RuntimeDir()
}
