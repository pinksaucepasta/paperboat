//go:build windows

package hostruntimecmd

import (
	"os/user"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// trustedRootForTest gives the test's statedir a root\ only SYSTEM and Administrators may write, as paperboatd's is
// (statedir.Ensure needs an elevated process).
func trustedRootForTest(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process")
	}
	// Folders made while Administrators is the default owner: statedir.Ensure refuses ones another account made.
	windowstest.OwnNewObjectsAsAdministrators(t)
	dir := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(dir, "state"), filepath.Join(dir, "run")))
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := statedir.Ensure(statedir.Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid}); err != nil {
		t.Fatal(err)
	}
}
