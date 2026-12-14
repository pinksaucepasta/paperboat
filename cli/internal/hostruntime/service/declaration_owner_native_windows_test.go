//go:build windows

package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

func requireElevatedDeclarationFixture(t *testing.T) *windows.SID {
	t.Helper()
	var token windows.Token
	err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token)
	if err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if !token.IsElevated() || user.User.Sid.String() == "S-1-5-18" {
		t.Skip("elevated enrolled administrator fixture required")
	}
	sid, err := user.User.Sid.Copy()
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func wellKnownSID(t *testing.T, kind windows.WELL_KNOWN_SID_TYPE) *windows.SID {
	t.Helper()
	sid, err := windows.CreateWellKnownSid(kind)
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

// plantDirectory creates path with the given owner and protected DACL, as another account (or an older state) would.
func plantDirectory(t *testing.T, path string, owner *windows.SID, sddl string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil)
	}); err != nil {
		t.Fatal(err)
	}
}

func requireCustody(t *testing.T, path string, owner *windows.SID, sddl string) {
	t.Helper()
	if !windowssecurity.OwnerMatchesSID(path, owner) || !windowssecurity.ProtectedDACLMatches(path, sddl) {
		t.Fatalf("%s: want owner %s and %s", path, owner, sddl)
	}
}

func TestCreateProtectedWindowsDirectoryCreatesMissingParents(t *testing.T) {
	requireElevatedDeclarationFixture(t)
	// The parent is missing too: it is created protected, like C:\ProgramData\Paperboat on a fresh machine. Hosted
	// runners give an elevated token the user as default owner; that must not become the owner of either folder.
	root := filepath.Join(t.TempDir(), "Paperboat", "services")
	if err := CreateProtectedWindowsDirectory(root); err != nil {
		t.Fatal(err)
	}
	requireCustody(t, filepath.Dir(root), wellKnownSID(t, windows.WinBuiltinAdministratorsSid), declarationDirectoryDACL)
	requireCustody(t, root, wellKnownSID(t, windows.WinBuiltinAdministratorsSid), declarationDirectoryDACL)
}

func TestDeclarationDirectoryJunctionIsRefused(t *testing.T) {
	requireElevatedDeclarationFixture(t)
	parent := filepath.Join(t.TempDir(), "Paperboat")
	plantDirectory(t, parent, wellKnownSID(t, windows.WinBuiltinAdministratorsSid), declarationDirectoryDACL)
	target := filepath.Join(t.TempDir(), "elsewhere")
	administrators := wellKnownSID(t, windows.WinBuiltinAdministratorsSid)
	plantDirectory(t, target, administrators, declarationDirectoryDACL)
	root := filepath.Join(parent, "services")
	if output, err := exec.Command("cmd.exe", "/c", "mklink", "/J", root, target).CombinedOutput(); err != nil {
		t.Fatalf("create junction: %v: %s", err, output)
	}
	handle, err := openProtectedWindowsDirectory(root)
	if !errors.Is(err, ErrInvalidDefinition) {
		if handle != 0 {
			windows.CloseHandle(handle)
		}
		t.Fatalf("openProtectedWindowsDirectory(junction) = %v, want a refusal", err)
	}
	requireCustody(t, target, administrators, declarationDirectoryDACL)
}
