//go:build windows

package statedir

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// checkTrusted refuses a root\ file that is a reparse point or that SYSTEM, Administrators or this process's own
// account did not create: users may create folders under ProgramData, so a file a user planted before the install
// (and still owns, with WRITE_DAC) is never trusted.
func checkTrusted(path string, _ os.FileInfo) error {
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(path), windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a link", path)
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	if !TrustedWindowsOwner(owner) {
		return fmt.Errorf("%s is owned by another account; remove it as an administrator and run the installer again", path)
	}
	return nil
}

// TrustedWindowsOwner is SYSTEM, BUILTIN\Administrators (an elevated administrator's default owner) or the account
// this process runs as (SYSTEM for paperboatd; tests run unelevated).
func TrustedWindowsOwner(owner *windows.SID) bool {
	if owner == nil {
		return false
	}
	if owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return true
	}
	// An elevated process (the installer) trusts only SYSTEM and Administrators: its own account could have planted
	// the object unelevated.
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	return err == nil && !token.IsElevated() && windows.EqualSid(owner, user.User.Sid)
}
