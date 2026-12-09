//go:build windows

package hostinstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// The state directories' DACLs (protected: nothing inherited from ProgramData).
//
//	Base   SYSTEM + Administrators full; the login user may list and traverse (to reach user\)
//	root\  SYSTEM + Administrators only (inherited by its contents)
//	run\   the same as root\ (Windows uses named pipes; the directory only exists for statedir.RunDir())
//	user\  SYSTEM + Administrators + the login user, full, inherited by what is created inside
func windowsBaseDACL(userSID string) string {
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;" + userSID + ")"
}

func windowsRootDACL() string { return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" }

func windowsUserDACL(userSID string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + userSID + ")"
}

func validWindowsSID(value string) bool {
	sid, err := windows.StringToSid(value)
	return err == nil && sid != nil && sid.IsValid() && sid.String() == value
}

// PrepareWindowsStateDirs creates Base, root\, root\update, root\logs, run\ and user\ and sets each one's DACL by
// handle, opened without following a reparse point; it refuses a reparse point or non-directory in their place.
// Nothing inside user\ is opened (amendment B8): its new ACE reaches what the login user creates there by inheritance.
func PrepareWindowsStateDirs(install statedir.Install) error {
	if !validWindowsSID(install.SID) {
		return fmt.Errorf("%w: the install record has no valid Windows SID", ErrInvalidRequest)
	}
	for _, item := range []struct{ path, dacl string }{
		{statedir.Base(), windowsBaseDACL(install.SID)},
		{statedir.RootDir(), windowsRootDACL()},
		{statedir.UpdateDir(), windowsRootDACL()},
		{filepath.Join(statedir.RootDir(), "logs"), windowsRootDACL()},
		{statedir.RunDir(), windowsRootDACL()},
		{statedir.UserDir(), windowsUserDACL(install.SID)},
	} {
		if err := ensureWindowsDirectoryDACL(item.path, item.dacl); err != nil {
			return fmt.Errorf("preparing %s: %w", item.path, err)
		}
	}
	return nil
}

func ensureWindowsDirectoryDACL(path, sddl string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	handle, err := openWindowsDirectoryNoFollow(path, windows.READ_CONTROL|windows.WRITE_DAC)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return setWindowsHandleDACL(handle, sddl)
}

// openWindowsDirectoryNoFollow opens path itself (FILE_FLAG_OPEN_REPARSE_POINT) and refuses anything but a plain
// directory.
func openWindowsDirectoryNoFollow(path string, access uint32) (windows.Handle, error) {
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(path), access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		windows.CloseHandle(handle)
		return 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		windows.CloseHandle(handle)
		return 0, fmt.Errorf("%s is not a plain directory", path)
	}
	return handle, nil
}

func setWindowsHandleDACL(handle windows.Handle, sddl string) error {
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// ChangeWindowsUserTree gives user\ to another login user (set-user only; paperboatd stopped both children). It
// walks the tree by handle without following reparse points, skips files with more than one link (a hard link could
// point outside user\), and replaces each object's DACL: directories get the inheritable user DACL, files the same
// ACEs without inheritance flags.
func ChangeWindowsUserTree(from, to statedir.Install) error {
	if !validWindowsSID(to.SID) {
		return fmt.Errorf("%w: the new login user has no valid Windows SID", ErrInvalidRequest)
	}
	root := statedir.UserDir()
	handle, err := openWindowsDirectoryNoFollow(root, windows.READ_CONTROL|windows.WRITE_DAC)
	if err != nil {
		return err
	}
	err = setWindowsHandleDACL(handle, windowsUserDACL(to.SID))
	windows.CloseHandle(handle)
	if err != nil {
		return err
	}
	return changeWindowsTree(root, to.SID, 0)
}

const maxWindowsUserTreeDepth = 64

func changeWindowsTree(directory, sid string, depth int) error {
	if depth > maxWindowsUserTreeDepth {
		return fmt.Errorf("%s is nested too deeply", directory)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	var result error
	fileDACL := strings.ReplaceAll(windowsUserDACL(sid), "OICI", "")
	for _, entry := range entries {
		path := filepath.Join(directory, entry.Name())
		handle, err := windows.CreateFile(windows.StringToUTF16Ptr(path), windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
			windows.CloseHandle(handle)
			result = errors.Join(result, err)
			continue
		}
		reparse := info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
		isDir := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
		switch {
		case reparse:
			// A link or junction: never followed and never changed (its target may be anywhere).
		case isDir:
			result = errors.Join(result, setWindowsHandleDACL(handle, windowsUserDACL(sid)))
		case info.NumberOfLinks > 1:
			// Another name for this file may be outside user\.
		default:
			result = errors.Join(result, setWindowsHandleDACL(handle, fileDACL))
		}
		windows.CloseHandle(handle)
		if isDir && !reparse {
			result = errors.Join(result, changeWindowsTree(path, sid, depth+1))
		}
	}
	return result
}
