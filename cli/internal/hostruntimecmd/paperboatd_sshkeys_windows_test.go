//go:build windows

package hostruntimecmd

import (
	"os/user"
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
	windowstest.OwnNewObjectsAsAdministrators(t)
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := statedir.Ensure(statedir.Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid}); err != nil {
		t.Fatal(err)
	}
}
