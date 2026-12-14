//go:build windows

package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"

	"golang.org/x/sys/windows"
)

const declarationDirectoryDACL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// Rights that let an account plant, swap or re-secure a child of a directory (0x40 is FILE_DELETE_CHILD).
const windowsDirectoryWriteRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | 0x40 |
	windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_ALL | windows.GENERIC_WRITE

// openProtectedWindowsDirectory creates a missing directory owned by Administrators with the canonical DACL (an
// elevated token's default owner may be the user itself) and opens it without following reparse points. The
// handle carries WRITE_DAC and WRITE_OWNER for the custody transfer.
func openProtectedWindowsDirectory(path string) (windows.Handle, error) {
	descriptor, err := windows.SecurityDescriptorFromString("O:BA" + declarationDirectoryDACL)
	if err != nil {
		return 0, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return 0, err
	}
	// The token's default owner is pinned too: Windows may otherwise substitute it for the descriptor's owner.
	if err := windowssecurity.WithRestorePrivilegeAndOwner(administrators, func() error {
		return windows.CreateDirectory(name, &attributes)
	}); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return 0, fmt.Errorf("create %s: %w", path, err)
	}
	runtime.KeepAlive(descriptor)
	var handle windows.Handle
	err = windowssecurity.WithRestorePrivilege(func() (openErr error) {
		handle, openErr = windows.CreateFile(name, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		return openErr
	})
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", path, err)
	}
	var information windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &information); err != nil {
		return 0, errors.Join(fmt.Errorf("inspect %s: %w", path, err), windows.CloseHandle(handle))
	}
	if information.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || information.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return 0, errors.Join(refusedWindowsDirectory(path, "is a junction, link or file instead of a directory"), windows.CloseHandle(handle))
	}
	return handle, nil
}

// CreateProtectedWindowsDirectory creates path and its missing parents owned by Administrators with the SYSTEM and
// Administrators DACL already set at creation, so a fresh folder is never owned by the installing user. An existing
// directory is left as it is for the caller's own custody check.
func CreateProtectedWindowsDirectory(path string) error {
	path = filepath.Clean(path)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if parent := filepath.Dir(path); parent != path {
		if err := CreateProtectedWindowsDirectory(parent); err != nil {
			return err
		}
	}
	handle, err := openProtectedWindowsDirectory(path)
	if err != nil {
		return err
	}
	return windows.CloseHandle(handle)
}

func refusedWindowsDirectory(path, reason string) error {
	return fmt.Errorf("Paperboat refuses %s: it %s; remove it as an administrator and run pb install again: %w", path, reason, ErrInvalidDefinition)
}

// atomicfile.Write uses MOVEFILE_WRITE_THROUGH on Windows. Opening a directory
// with os.Open and calling Sync returns access denied, so there is no second
// POSIX-style directory fsync to perform after declaration removal.
func syncServiceDirectory(path string) error {
	err := validateWindowsDirectoryNoReparse(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
