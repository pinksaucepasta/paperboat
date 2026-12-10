//go:build windows

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// Fixtures for the removeOwnedTree tests. On a GitHub Windows runner an elevated token's new folders are owned by
// the runneradmin user SID, not by BUILTIN\Administrators, and removeOwnedTree (rightly) refuses a tree the
// current account owns when elevated. Real install roots are Administrators-owned: ensureWindowsDirectoryDACL
// gives a folder the installer just created to Administrators and sets its protected DACL. These helpers make a
// test root the way the installer leaves one, whichever account the test process runs as.

// makeAdministratorsOwnedTreeRoot creates root owned by BUILTIN\Administrators with the protected DACL the
// installer sets on an install root (windowsRootDACL), so removeOwnedTree reaches the behaviour under test.
func makeAdministratorsOwnedTreeRoot(t *testing.T, root string) {
	t.Helper()
	requireElevatedForOwnedTree(t)
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	setTreeFixtureSecurity(t, root, administrators, windowsRootDACL())
}

// makeForeignOwnedTreeRoot creates root owned by BUILTIN\Users, a real SID TrustedWindowsOwner never trusts,
// elevated or not, keeping the temp directory's access list so the current account can still open the root and
// the owner check is what refuses it.
func makeForeignOwnedTreeRoot(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	if statedir.TrustedWindowsOwner(users) {
		t.Fatalf("fixture: %s is a trusted owner", users)
	}
	setTreeFixtureSecurity(t, root, users, "")
}

// setTreeFixtureSecurity sets path's owner, and its protected DACL when sddl is not empty. Setting an owner
// other than the caller's needs SeRestorePrivilege held by an elevated token; without it, it is still allowed
// for a group the caller belongs to, so the plain call is tried first.
func setTreeFixtureSecurity(t *testing.T, path string, owner *windows.SID, sddl string) {
	t.Helper()
	info := windows.SECURITY_INFORMATION(windows.OWNER_SECURITY_INFORMATION)
	var acl *windows.ACL
	if sddl != "" {
		descriptor, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatal(err)
		}
		if acl, _, err = descriptor.DACL(); err != nil {
			t.Fatal(err)
		}
		info |= windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	apply := func() error {
		return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, owner, nil, acl, nil)
	}
	if err := apply(); err != nil {
		if retryErr := windowssecurity.WithRestorePrivilege(apply); retryErr != nil {
			if allowed, cerr := checkAdministrator(); cerr == nil && !allowed {
				t.Skipf("fixture: setting the owner of %s needs elevation: %v (with SeRestorePrivilege: %v)", path, err, retryErr)
			}
			t.Fatalf("fixture: setting the owner of %s: %v (with SeRestorePrivilege: %v)", path, err, retryErr)
		}
	}
	if !windowssecurity.OwnerMatchesSID(path, owner) {
		t.Fatalf("fixture: %s is not owned by %s", path, owner)
	}
	if sddl != "" && !windowssecurity.ProtectedDACLMatches(path, sddl) {
		t.Fatalf("fixture: %s does not have the expected protected access list %q", path, sddl)
	}
}
