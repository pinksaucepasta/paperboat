//go:build windows

package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

// openTrusted opens path without following a reparse point (FILE_FLAG_OPEN_REPARSE_POINT; a link in its place is
// refused) and checks the opened handle: a regular file whose owner is SYSTEM or Administrators. root\ itself has
// a protected SYSTEM + Administrators DACL (Ensure), so no other account can create or replace a file there.
func openTrusted(path string) (*os.File, error) {
	path = filepath.Clean(path)
	name, err := windows.UTF16PtrFromString(windowssecurity.LongPath(path))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		windows.CloseHandle(handle)
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if !trustedHandleOwner(handle) {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("%s is not owned by SYSTEM or Administrators", path)
	}
	return os.NewFile(uintptr(handle), path), nil
}

func trustedHandleOwner(handle windows.Handle) bool {
	for _, known := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		sid, err := windows.CreateWellKnownSid(known)
		if err == nil && windowssecurity.HandleOwnerMatchesSID(handle, sid) {
			return true
		}
	}
	return false
}

// rootFileDACL is root\'s access for one file: SYSTEM and Administrators only, protected. The owner is the
// writer's default owner (SYSTEM for paperboatd, Administrators for an elevated terminal), which openTrusted accepts.
const rootFileDACL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)"

func rootFileOptions() atomicfile.Options {
	return atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: rootFileDACL}
}
