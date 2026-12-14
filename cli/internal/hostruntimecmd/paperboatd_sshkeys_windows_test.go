//go:build windows

package hostruntimecmd

import (
	"os"
	"os/user"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// otherLoginUserForTest is an account set-user accepts: this test's own (the test record is uid 1000, Windows -1).
func otherLoginUserForTest(t *testing.T) string {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return account.Username[strings.LastIndex(account.Username, `\`)+1:] // DOMAIN\name
}

// trustedRootForTest gives the test's statedir a root\ only SYSTEM and Administrators may write, as paperboatd's is:
// Base\, root\ and user\ with the protected DACLs the deleted statedir.Ensure wrote, recreated here as a fixture
// (the elevated test process owns what it creates as Administrators).
func trustedRootForTest(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process")
	}
	windowstest.OwnNewObjectsAsAdministrators(t)
	t.Setenv(localtestroot.EnvName, t.TempDir())
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := windows.StringToSid(account.Uid)
	if err != nil || !sid.IsValid() {
		t.Fatalf("test account SID %q: %v", account.Uid, err)
	}
	for _, step := range []struct{ path, dacl string }{
		{statedir.Base(), "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a9;;;" + sid.String() + ")"},
		{statedir.RootDir(), "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"},
		{statedir.UserDir(), windowssecurity.OwnerFullControlDirectoryDACL(sid.String())},
	} {
		if err := os.MkdirAll(step.path, 0o700); err != nil {
			t.Fatal(err)
		}
		descriptor, err := windows.SecurityDescriptorFromString(step.dacl)
		if err != nil {
			t.Fatal(err)
		}
		dacl, _, err := descriptor.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetNamedSecurityInfo(step.path, windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			t.Fatal(err)
		}
	}
}
