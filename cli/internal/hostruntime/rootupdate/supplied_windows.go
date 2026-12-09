//go:build windows

package rootupdate

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// openSupplied opens path with one handle, refuses a reparse point (the open does not follow one), and requires the
// opened file, not the name, to be owned by SYSTEM or Administrators (admin_acl_windows.go's rule). The handle is
// shared for reading only, so nobody can write the file while it is copied.
func openSupplied(path string) (*os.File, error) {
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
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil || descriptor == nil {
		file.Close()
		return nil, fmt.Errorf("%s: its owner could not be read: %v", path, err)
	}
	if owner, _, err := descriptor.Owner(); err != nil || owner == nil || !adminSID(owner) {
		file.Close()
		return nil, fmt.Errorf("%s is not owned by SYSTEM or Administrators (copy it from an elevated shell)", path)
	}
	return file, nil
}
