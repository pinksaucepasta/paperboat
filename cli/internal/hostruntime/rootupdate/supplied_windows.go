//go:build windows

package rootupdate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// GetFinalPathNameByHandle flags (both 0 in the Windows SDK; x/sys/windows does not name them).
const (
	fileNameNormalized = 0x0
	volumeNameDOS      = 0x0
)

// openSupplied opens path with one handle, refuses a reparse point (the open does not follow one), and requires the
// opened file, not the name, to be owned by SYSTEM or Administrators (admin_acl_windows.go's rule). The handle is
// shared for reading only, so nobody can write the file while it is copied. Errors never name the path: they reach
// last.json, which every local account can read.
func openSupplied(path string) (*os.File, error) {
	// Only a plain path on a fixed local drive: no UNC share, device name, stream or removable/network drive (their
	// owner and bytes are another machine's or another user's to choose).
	if !plainDrivePath(path) {
		return nil, errors.New(`the path is not a plain drive path (X:\...)`)
	}
	if windows.GetDriveType(windows.StringToUTF16Ptr(path[:3])) != windows.DRIVE_FIXED {
		return nil, errors.New("the file is not on a fixed local drive")
	}
	if err := checkNoJunctions(filepath.Dir(path)); err != nil {
		return nil, err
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
	// A directory above may have been swapped for a junction after checkNoJunctions: the handle says where it is.
	if final, err := finalPath(handle); err != nil || !strings.EqualFold(final, path) {
		file.Close()
		return nil, errors.New("the file is not where its path says: a directory above it was redirected; give the full long path")
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		file.Close()
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		file.Close()
		return nil, errors.New("the file is a link")
	}
	if info.NumberOfLinks != 1 {
		file.Close()
		return nil, errors.New("the file has more than one name")
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || descriptor == nil || !descriptor.IsValid() {
		file.Close()
		return nil, fmt.Errorf("its security descriptor could not be read: %v", err)
	}
	// Owner and access list: a file copied into a user's folder is owned by Administrators but still writable by
	// that user, who could swap its bytes before they are copied.
	if err := checkAdminDescriptor("the supplied file", descriptor); err != nil {
		file.Close()
		return nil, fmt.Errorf("%w (copy it to a folder only administrators can write, from an elevated shell)", err)
	}
	return file, nil
}

// plainDrivePath accepts only a clean absolute X:\... path with no further colon (an NTFS stream).
func plainDrivePath(path string) bool {
	if len(path) < 3 || path[1] != ':' || path[2] != '\\' || strings.Contains(path[2:], ":") {
		return false
	}
	drive := path[0]
	return ('a' <= drive && drive <= 'z' || 'A' <= drive && drive <= 'Z') && path == filepath.Clean(path) && filepath.IsAbs(path)
}

// finalPath is the opened file's normalized DOS path (without its \\?\ prefix).
func finalPath(handle windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for range 2 {
		n, err := windows.GetFinalPathNameByHandle(handle, &buf[0], uint32(len(buf)), fileNameNormalized|volumeNameDOS)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			return strings.TrimPrefix(windows.UTF16ToString(buf[:n]), `\\?\`), nil
		}
		buf = make([]uint16, n) // too small: n is the size needed, with its terminating zero
	}
	return "", errors.New("the file's path changed while it was read")
}

// checkNoJunctions refuses a path with a junction or other reparse point in any directory above the file: one the
// owner of a writable parent could point elsewhere. (A drive root is the end of the walk.)
func checkNoJunctions(dir string) error {
	for {
		name, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
		attributes, err := windows.GetFileAttributes(name)
		if err != nil {
			return err
		}
		if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return errors.New("a directory above the file is a link or junction")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}
