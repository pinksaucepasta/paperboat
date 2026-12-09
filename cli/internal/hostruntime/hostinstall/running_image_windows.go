//go:build windows

package hostinstall

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"golang.org/x/sys/windows"
)

var procGetMappedFileName = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetMappedFileNameW")

// pinnedExecutable is an executable held open so it cannot be written, renamed or deleted, with its digest. Its bytes
// are read only through file: reopening path could reach another file (a junction in it repointed meanwhile).
type pinnedExecutable struct {
	path   string
	file   *os.File
	length int64
	sha256 string
}

func (p pinnedExecutable) close() { _ = p.file.Close() }

// pinRunningImage pins this process's own pb.exe to install it: the file at its path must be the image this elevated
// process was started from, not one swapped in there afterwards (the user's folder). The caller keeps it pinned until
// the staged copy is verified.
func pinRunningImage() (pinnedExecutable, error) {
	path, err := os.Executable()
	if err != nil {
		return pinnedExecutable{}, err
	}
	image, err := runningImageName()
	if err != nil {
		return pinnedExecutable{}, err
	}
	return pinImage(path, image)
}

// pinImage pins path, which must be the running image named image. Looking the name up and opening it are separate
// steps: the image renamed away and another file linked at its old name in between would match by file ID. The pin
// denies renames, so the image still having that name after the pin proves the pinned file is the image.
func pinImage(path, image string) (pinnedExecutable, error) {
	pinned, err := pinExecutable(path, image)
	if err != nil {
		return pinnedExecutable{}, err
	}
	if again, err := runningImageName(); err != nil || !strings.EqualFold(again, image) {
		pinned.close()
		return pinnedExecutable{}, errors.Join(fmt.Errorf("%s was replaced after this program started; run the command again", path), err)
	}
	return pinned, nil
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
// path, \Device\..., compared by file ID: the mapped name may use 8.3 short names), and digests it through the handle.
func pinExecutable(path, image string) (pinnedExecutable, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return pinnedExecutable{}, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return pinnedExecutable{}, fmt.Errorf("open %s to install it: %w", path, err)
	}
	pinned := pinnedExecutable{path: path, file: os.NewFile(uintptr(handle), path)}
	if same, err := sameWindowsFile(handle, `\\?\GLOBALROOT`+image); err != nil || !same {
		pinned.close()
		return pinnedExecutable{}, errors.Join(fmt.Errorf("%s was replaced after this program started; run the command again", path), err)
	}
	if pinned.length, pinned.sha256, err = pinned.copyTo(io.Discard); err != nil {
		pinned.close()
		return pinnedExecutable{}, err
	}
	return pinned, nil
}

// copyTo writes the pinned bytes to w from the start and returns their length and SHA-256.
func (p pinnedExecutable) copyTo(w io.Writer) (int64, string, error) {
	if _, err := p.file.Seek(0, io.SeekStart); err != nil {
		return 0, "", err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, hash), io.LimitReader(p.file, installsource.MaxBytes+1))
	if err != nil {
		return 0, "", fmt.Errorf("read %s: %w", p.path, err)
	}
	if n < 1 || n > installsource.MaxBytes {
		return 0, "", installsource.ErrInvalid
	}
	return n, hex.EncodeToString(hash.Sum(nil)), nil
}

// fileIDInfo is FILE_ID_INFO: the volume serial and 128-bit file ID that name one file (ReFS IDs need all 128 bits).
type fileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

func windowsFileID(handle windows.Handle) (fileIDInfo, error) {
	var info fileIDInfo
	err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return info, err
}

// sameWindowsFile reports whether handle is the file at path (same FILE_ID_INFO).
func sameWindowsFile(handle windows.Handle, path string) (bool, error) {
	other, err := windows.CreateFile(windows.StringToUTF16Ptr(path), windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(other)
	a, errA := windowsFileID(handle)
	b, errB := windowsFileID(other)
	if err := errors.Join(errA, errB); err != nil {
		return false, err
	}
	return a == b, nil
}
