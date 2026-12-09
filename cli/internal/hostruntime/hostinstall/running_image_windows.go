//go:build windows

package hostinstall

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"golang.org/x/sys/windows"
)

var procGetMappedFileName = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetMappedFileNameW")

// pinnedExecutable is an executable held open so it cannot be written, renamed or deleted, with its digest.
type pinnedExecutable struct {
	path   string
	length int64
	sha256 string
	handle windows.Handle
}

func (p pinnedExecutable) close() { _ = windows.CloseHandle(p.handle) }

// pinRunningImage pins this process's own pb.exe to install it (pairing): the file at its path must be the image this
// elevated process was started from, not one swapped in there afterwards (the user's folder). The caller keeps it
// pinned until the staged copy is verified against the digest.
func pinRunningImage() (pinnedExecutable, error) {
	path, err := os.Executable()
	if err != nil {
		return pinnedExecutable{}, err
	}
	image, err := runningImageName()
	if err != nil {
		return pinnedExecutable{}, err
	}
	return pinExecutable(path, image)
}

// runningImageName is the NT name (\Device\...) of the file this process's image is mapped from; it follows renames.
func runningImageName() (string, error) {
	var module windows.Handle
	const unchangedRefcount = 0x2 // GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT
	if err := windows.GetModuleHandleEx(unchangedRefcount, nil, &module); err != nil {
		return "", fmt.Errorf("find this program's image: %w", err)
	}
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	n, _, callErr := procGetMappedFileName.Call(uintptr(windows.CurrentProcess()), uintptr(module), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if n == 0 {
		return "", fmt.Errorf("find this program's image file: %w", callErr)
	}
	return windows.UTF16ToString(buffer[:n]), nil
}

// pinExecutable opens path denying writes, renames and deletes, refuses it unless it is the same file as image (an NT
// path, \Device\..., compared by volume and file ID: the mapped name may use 8.3 short names), and digests it.
func pinExecutable(path, image string) (pinnedExecutable, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return pinnedExecutable{}, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return pinnedExecutable{}, fmt.Errorf("open %s to install it: %w", path, err)
	}
	pinned := pinnedExecutable{path: path, handle: handle}
	if same, err := sameWindowsFile(handle, image); err != nil || !same {
		pinned.close()
		return pinnedExecutable{}, errors.Join(fmt.Errorf("%s was replaced after this program started; run the pairing command again", path), err)
	}
	if pinned.length, pinned.sha256, err = installsource.Digest(path); err != nil {
		pinned.close()
		return pinnedExecutable{}, err
	}
	return pinned, nil
}

// sameWindowsFile reports whether handle is the file at the NT path image (same volume serial and file index).
func sameWindowsFile(handle windows.Handle, image string) (bool, error) {
	other, err := windows.CreateFile(windows.StringToUTF16Ptr(`\\?\GLOBALROOT`+image), windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(other)
	var a, b windows.ByHandleFileInformation
	if err := errors.Join(windows.GetFileInformationByHandle(handle, &a), windows.GetFileInformationByHandle(other, &b)); err != nil {
		return false, err
	}
	return a.VolumeSerialNumber == b.VolumeSerialNumber && a.FileIndexHigh == b.FileIndexHigh && a.FileIndexLow == b.FileIndexLow, nil
}
