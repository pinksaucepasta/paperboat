//go:build windows

package rootupdate

import (
	"os/user"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// testRoot points statedir at a fresh directory laid out by statedir.Ensure (root\ is SYSTEM + Administrators only,
// as paperboatd's is), so every root file passes the real trusted checks. That needs an elevated process: the tests
// that call it are in cli/tools/win-test-exec/elevated_tests.txt.
func testRoot(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process: root\\ is SYSTEM + Administrators only")
	}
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

// folderSecurity is what a login user's access to dir hangs on: its owner and access list.
func folderSecurity(t *testing.T, dir string) string {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor.String()
}
