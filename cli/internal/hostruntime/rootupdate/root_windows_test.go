//go:build windows

package rootupdate

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// testRoot points statedir at a fresh directory laid out like a real install
// (base\, root\ SYSTEM + Administrators only, user\ owned by the login user),
// so every root file passes the real trusted checks. That needs an elevated
// process: the tests that call it are in cli/tools/win-test-exec/elevated_tests.txt.
func testRoot(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process: root\\ is SYSTEM + Administrators only")
	}
	windowstest.OwnNewObjectsAsAdministrators(t)
	dir := t.TempDir()
	t.Setenv(localtestroot.EnvName, filepath.Clean(dir))
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ensureTestRoot(t, account.Uid)
}

// ensureTestRoot creates Base(), RootDir() and UserDir() and sets their
// protected DACLs, as the installer does for a real state root.
func ensureTestRoot(t *testing.T, userSID string) {
	t.Helper()
	baseDACL := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a9;;;" + userSID + ")"
	rootDACL := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	for _, step := range []struct {
		path, dacl string
	}{
		{statedir.Base(), baseDACL},
		{statedir.RootDir(), rootDACL},
		{statedir.UserDir(), windowssecurity.OwnerFullControlDirectoryDACL(userSID)},
	} {
		if err := os.MkdirAll(step.path, 0o700); err != nil {
			t.Fatal(err)
		}
		setTestProtectedDACL(t, step.path, step.dacl)
	}
}

func setTestProtectedDACL(t *testing.T, path, sddl string) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(&os.PathError{Op: "set access", Path: path, Err: err})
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
