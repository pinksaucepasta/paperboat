//go:build windows

package rootupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func setOwner(t *testing.T, path string, owner *windows.SID) error {
	t.Helper()
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
}

// trustOwner makes the file Administrators-owned, as a file made from an elevated shell is.
func trustOwner(t *testing.T, path string) {
	t.Helper()
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	// Giving a file to a group needs SeRestorePrivilege (held, disabled, by an administrator's token).
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeRestorePrivilege"), &luid); err != nil {
		t.Fatal(err)
	}
	privileges := windows.Tokenprivileges{PrivilegeCount: 1, Privileges: [1]windows.LUIDAndAttributes{{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}}}
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	if err := windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := setOwner(t, path, administrators); err != nil {
		// A session whose token cannot own files as Administrators (not elevated) cannot make one.
		t.Skipf("cannot make a file Administrators-owned in this session: %v", err)
	}
}

// The owner is read from the opened handle: a file owned by the plain user is refused, the same file owned by
// Administrators is opened.
func TestOpenSuppliedChecksTheOwnerOfTheHandle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pb-supplied")
	if err := os.WriteFile(path, []byte("supplied binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if adminSID(user.User.Sid) {
		t.Skip("the test user is itself SYSTEM or Administrators")
	}
	if err := setOwner(t, path, user.User.Sid); err != nil {
		t.Fatal(err)
	}
	if file, err := openSupplied(path); err == nil {
		file.Close()
		t.Fatal("opened a file owned by a plain user")
	}
	trustOwner(t, path)
	file, err := openSupplied(path)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
}

// A junction in any directory above the file is refused, whoever owns the file.
func TestOpenSuppliedRefusesAJunctionAbovePath(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "pb-supplied"), []byte("supplied binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, real).CombinedOutput(); err != nil {
		t.Skipf("cannot make a junction here: %v: %s", err, out)
	}
	file, err := openSupplied(filepath.Join(link, "pb-supplied"))
	if err == nil {
		file.Close()
		t.Fatal("a path through a junction was opened")
	}
	if !strings.Contains(err.Error(), "junction") {
		t.Fatalf("err = %v, want the junction refusal", err)
	}
}
