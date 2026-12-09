//go:build windows

package rootupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// openSupplied opens path with one handle, refuses a reparse point (the open does not follow one), and requires the
// opened file, not the name, to be owned by SYSTEM or Administrators (admin_acl_windows.go's rule). The handle is
// shared for reading only, so nobody can write the file while it is copied.
func openSupplied(path string) (*os.File, error) {
	// Only a plain drive path: no UNC share or device name (their owner and bytes are another machine's to choose).
	// shortcut: a junction in a parent directory is not checked; the file's own owner and access list still must
	// be administrators-only, so a redirect can only reach another administrator-only file. Upgrade when needed.
	if path != filepath.Clean(path) || strings.HasPrefix(path, `\\`) {
		return nil, fmt.Errorf("%s is not a plain drive path", path)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		file.Close()
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		file.Close()
		return nil, fmt.Errorf("%s is a link", path)
	}
	if info.NumberOfLinks != 1 {
		file.Close()
		return nil, fmt.Errorf("%s has more than one name", path)
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || descriptor == nil || !descriptor.IsValid() {
		file.Close()
		return nil, fmt.Errorf("%s: its security descriptor could not be read: %v", path, err)
	}
	// Owner and access list: a file copied into a user's folder is owned by Administrators but still writable by
	// that user, who could swap its bytes before they are copied.
	if err := checkAdminDescriptor(path, descriptor); err != nil {
		file.Close()
		return nil, fmt.Errorf("%w (copy it to a folder only administrators can write, from an elevated shell)", err)
	}
	return file, nil
}
