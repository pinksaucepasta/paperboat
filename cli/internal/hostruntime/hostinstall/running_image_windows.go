//go:build windows

package hostinstall

import (
	"errors"
	"fmt"
	"os"
	"strings"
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

// pinExecutable opens path denying writes, renames and deletes, refuses it unless it is the file named image (an NT
// path, \Device\...), and digests it.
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
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0x2) // VOLUME_NAME_NT, as K32GetMappedFileNameW answers
	if err == nil && (n == 0 || int(n) >= len(buffer)) {
		err = errors.New("path too long")
	}
	if err != nil {
		pinned.close()
		return pinnedExecutable{}, fmt.Errorf("resolve %s: %w", path, err)
	}
	if opened := windows.UTF16ToString(buffer[:n]); !strings.EqualFold(opened, image) {
		pinned.close()
		return pinnedExecutable{}, fmt.Errorf("%s was replaced after this program started; run the pairing command again", path)
	}
	if pinned.length, pinned.sha256, err = installsource.Digest(path); err != nil {
		pinned.close()
		return pinnedExecutable{}, err
	}
	return pinned, nil
}
