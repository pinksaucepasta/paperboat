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

// tempDir is t.TempDir() in its long form: a CI TEMP can be an 8.3 short path, which openSupplied refuses (the
// handle's final path is the long one).
func tempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	buf := make([]uint16, 4*windows.MAX_PATH)
	n, err := windows.GetLongPathName(windows.StringToUTF16Ptr(dir), &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		t.Fatalf("long form of %s: %d, %v", dir, n, err)
	}
	return windows.UTF16ToString(buf[:n])
}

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
	// An elevated shell's file in a user's temp folder still inherits that user's write access, which openSupplied
	// refuses: make it administrators-only, as a file copied into an admin-only folder is.
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	setDACL(t, path, grant(administrators, windows.GENERIC_ALL), grant(system, windows.GENERIC_ALL))
}

func grant(sid *windows.SID, rights windows.ACCESS_MASK) windows.EXPLICIT_ACCESS {
	return windows.EXPLICIT_ACCESS{AccessPermissions: rights, AccessMode: windows.GRANT_ACCESS, Inheritance: windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(sid)}}
}

// setDACL replaces path's access list (protected: nothing is inherited) with exactly entries.
func setDACL(t *testing.T, path string, entries ...windows.EXPLICIT_ACCESS) {
	t.Helper()
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

// The owner is read from the opened handle: a file owned by the plain user is refused, the same file owned by
// Administrators is opened.
func TestOpenSuppliedChecksTheOwnerOfTheHandle(t *testing.T) {
	path := filepath.Join(tempDir(t), "pb-supplied")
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

// A file owned by Administrators that Users can write is refused: its bytes could be swapped before they are copied.
func TestOpenSuppliedRefusesAFileOthersCanWrite(t *testing.T) {
	path := filepath.Join(tempDir(t), "pb-supplied")
	if err := os.WriteFile(path, []byte("supplied binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	trustOwner(t, path)
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	setDACL(t, path, grant(administrators, windows.GENERIC_ALL), grant(users, windows.GENERIC_READ|windows.GENERIC_WRITE))
	file, err := openSupplied(path)
	if err == nil {
		file.Close()
		t.Fatal("opened a file Users can write")
	}
	if !strings.Contains(err.Error(), "writable by") {
		t.Fatalf("err = %v, want the writable-by refusal", err)
	}
}

// Only a clean X:\... path is opened: device and UNC forms, a share, a stream, a relative or an unclean path are
// refused by the path rule itself, before anything is opened. Needs no elevation.
func TestOpenSuppliedRefusesNonPlainPaths(t *testing.T) {
	for _, path := range []string{`\??\C:\x`, `\\?\C:\x`, `\\server\share\x`, `C:\dir\file:stream`, `relative\pb.exe`, `C:\a\..\b`} {
		file, err := openSupplied(path)
		if err == nil {
			file.Close()
			t.Fatalf("%s was opened", path)
		}
		if !strings.Contains(err.Error(), "plain drive path") {
			t.Fatalf("%s: err = %v, want the path-rule refusal", path, err)
		}
	}
}
