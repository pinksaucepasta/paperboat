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

// Directory DACLs (protected: nothing is inherited from ProgramData).
//
//	Base()  SYSTEM + Administrators full control; the login user may list and traverse it (this folder only)
//	root\   SYSTEM + Administrators only
//	user\   SYSTEM + Administrators + the login user, inherited by config\ runtime\ logs\ and every file
func baseDACL(userSID string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a9;;;" + userSID + ")"
}

const rootDACL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// Ensure creates Base(), root\ and user\ (with config\ runtime\ logs\) and sets their protected DACLs. A link or
// junction in place of any of them is refused, and so is a directory whose owner is not SYSTEM or Administrators
// (another account created it first). Named pipes replace RunDir() on Windows, so it is not created.
func Ensure(record Install) error {
	if record.LoginUser == "" {
		return errors.New("the install record names no login user")
	}
	sid, err := windows.StringToSid(record.SID)
	if err != nil || !sid.IsValid() {
		return fmt.Errorf("the install record has no valid account SID for %s", record.LoginUser)
	}
	userSID := sid.String()
	for _, step := range []struct {
		path, dacl string
	}{
		{Base(), baseDACL(userSID)},
		{RootDir(), rootDACL},
		{UserDir(), windowssecurity.OwnerFullControlDirectoryDACL(userSID)},
	} {
		if err := ensureWindowsDir(step.path); err != nil {
			return err
		}
		if err := setProtectedDACL(step.path, step.dacl); err != nil {
			return err
		}
	}
	for _, name := range []string{"config", "runtime", "logs"} {
		if err := ensureWindowsDir(filepath.Join(UserDir(), name)); err != nil {
			return err
		}
	}
	return nil
}

func ensureWindowsDir(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return fmt.Errorf("%s is not a directory (a link or a file is in its place); remove it and try again", path)
	}
	if !trustedPathOwner(path) {
		return fmt.Errorf("%s belongs to another account; Paperboat does not take it over", path)
	}
	return nil
}

func trustedPathOwner(path string) bool {
	for _, known := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		sid, err := windows.CreateWellKnownSid(known)
		if err == nil && windowssecurity.OwnerMatchesSID(path, sid) {
			return true
		}
	}
	return false
}

func setProtectedDACL(path, sddl string) error {
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return &os.PathError{Op: "set access", Path: path, Err: err}
	}
	return nil
}

// ChownToUser does nothing on Windows: user\ grants the login user full control and every file below inherits it.
// The path must still be inside UserDir().
func ChownToUser(path string) error {
	_, err := userRelative(path)
	return err
}
