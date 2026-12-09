//go:build windows

package rootupdate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// oldBinary is where the running pb.exe is moved aside; Windows lets a running executable be renamed but not
// replaced or deleted. It is removed on the next start (cleanupReplaced).
func oldBinary(binary string) string {
	return strings.TrimSuffix(binary, filepath.Ext(binary)) + ".old.exe"
}

// installBinary puts the verified file at source in place of binary: copy next to it, fsync, move the running
// pb.exe aside to pb.old.exe, move the new one in. If the second move fails the old one is moved back.
func installBinary(source, binary string, length int64, digest string) error {
	dir := filepath.Dir(binary)
	temp, _, _, err := copyVerified(source, dir, ".pb.new-*", length, digest)
	if err != nil {
		return err
	}
	old := oldBinary(binary)
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		os.Remove(temp)
		return err
	}
	if err := moveFile(binary, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		os.Remove(temp)
		return err
	}
	if err := moveFile(temp, binary); err != nil {
		if restoreErr := moveFile(old, binary); restoreErr != nil {
			return errors.Join(err, restoreErr)
		}
		os.Remove(temp)
		return err
	}
	return nil
}

func moveFile(from, to string) error {
	fromPtr, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return os.ErrNotExist
	}
	return err
}

// cleanupReplaced removes the pb.old.exe a previous update moved aside (the process that ran it has exited).
func cleanupReplaced(binary string) {
	_ = os.Remove(oldBinary(binary))
}

// Windows cannot fsync a directory handle opened with os.Open.
func isSyncUnsupported(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_INVALID_HANDLE)
}
