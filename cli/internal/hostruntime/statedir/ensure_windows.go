//go:build windows

package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

const rootDACL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// UserDirEnsure creates config\ runtime\ logs\ inside user\; it runs as the login user (pb daemon __userdir
// ensure). Each gets the login user as owner and the protected owner-only DACL the session catalog and the store
// check (an inherited copy of user\'s DACL was refused: "session owner identity or custody is invalid", fresh Windows
// installs 2026-12-14). The owner is set because an administrator's token (an S4U one too) creates objects owned
// by Administrators, and the catalog requires runtime\ to be the login user's own.
func UserDirEnsure() error {
	info, err := os.Lstat(UserDir())
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	dacl := windowssecurity.OwnerFullControlDirectoryDACL(user.User.Sid.String())
	if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return fmt.Errorf("%s is not a directory", UserDir())
	}
	for _, name := range []string{"config", "runtime", "logs"} {
		path := filepath.Join(UserDir(), name)
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return fmt.Errorf("%s is not a directory (a link or a file is in its place)", path)
		}
		if err := setProtectedDACL(path, dacl, user.User.Sid); err != nil {
			return err
		}
	}
	return nil
}

// setProtectedDACL sets path's protected DACL and, when owner is not nil, its owner (always allowed for the caller's
// own SID with WRITE_OWNER).
func setProtectedDACL(path, sddl string, owner *windows.SID) error {
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	information := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if owner != nil {
		information |= windows.OWNER_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, information, owner, nil, dacl, nil); err != nil {
		return &os.PathError{Op: "set access", Path: path, Err: err}
	}
	return nil
}
