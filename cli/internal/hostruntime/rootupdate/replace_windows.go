//go:build windows

package rootupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// stagePattern names the download beside pb.exe; the .exe suffix lets the staged binary be run for its version.
const stagePattern = ".pb.new-*.exe"

// asidePath is where the running pb.exe is moved: Windows lets a running image be renamed but not replaced or
// deleted, and the sessions child may keep an old image open while a terminal lives, so the name is unique per
// version and an existing one is never overwritten.
func asidePath(binary, version string) string {
	if !validVersion(version) {
		version = "unknown"
	}
	dir := filepath.Dir(binary)
	candidate := filepath.Join(dir, "pb.old-"+version+".exe")
	for n := 1; ; n++ {
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
		if os.Remove(candidate) == nil {
			return candidate
		}
		candidate = filepath.Join(dir, fmt.Sprintf("pb.old-%s-%d.exe", version, n))
	}
}

// swapIn gives the verified staged file pb.exe's access list (statedir.WindowsBinaryDACL: every local user reads and
// runs it, only SYSTEM and Administrators write it), moves the running pb.exe aside and the staged file in. If the
// second move fails, the old one is moved back with the access list it had. The list is set, not inherited from the
// folder, so a folder that lost the Users entry never yields a pb.exe other accounts cannot start (P-17).
func swapIn(ctx context.Context, staged, binary, replacedVersion string) error {
	if err := setBinaryDACL(staged); err != nil {
		return fmt.Errorf("setting the new pb.exe's access list (pb.exe is unchanged): %w; if this repeats, reinstall with pb install from an elevated terminal", err)
	}
	aside := asidePath(binary, replacedVersion)
	if err := moveFile(ctx, binary, aside); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := moveFile(ctx, staged, binary); err != nil {
		// Putting the old pb.exe back is not cut short by a cancelled update: it still gets the full retry bound.
		if restoreErr := moveFile(context.WithoutCancel(ctx), aside, binary); restoreErr != nil {
			return errors.Join(err, restoreErr)
		}
		return err
	}
	return nil
}

func setBinaryDACL(path string) error {
	descriptor, err := windows.SecurityDescriptorFromString(statedir.WindowsBinaryDACL)
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// moveFile renames from to to (never over an existing file), retrying while Windows reports from as still in use.
func moveFile(ctx context.Context, from, to string) error {
	fromPtr, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	err = retryLocked(ctx, "moving "+from+" to "+to, fileInUse, func() error {
		return moveFileEx(fromPtr, toPtr, windows.MOVEFILE_WRITE_THROUGH)
	})
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return os.ErrNotExist
	}
	return err
}

// moveFileEx is windows.MoveFileEx; tests replace it to count attempts.
var moveFileEx = windows.MoveFileEx

// fileInUse reports the errors Windows gives while a process still holds the file (an image that is releasing).
func fileInUse(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// cleanupReplaced removes moved-aside images and staged downloads that are no longer in use; one an old sessions
// child still runs stays until a later start.
func cleanupReplaced(binary string) {
	dir := filepath.Dir(binary)
	for _, pattern := range []string{"pb.old-*.exe", stagePattern} {
		matches, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, match := range matches {
			_ = os.Remove(match)
		}
	}
}

// checkBinaryLocation refuses to replace a pb.exe, or one in a directory, that someone other than SYSTEM or
// Administrators owns or can write: the updater does not rely on the installer's ACL alone (P7 review).
func checkBinaryLocation(binary string) error {
	for _, path := range []string{binary, filepath.Dir(binary)} {
		if err := checkAdminOnly(path); err != nil {
			return fmt.Errorf("%w; it is not updated in place", err)
		}
	}
	return nil
}

// Windows cannot fsync a directory handle opened with os.Open.
func isSyncUnsupported(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_INVALID_HANDLE)
}

// ownBinary: user mode is Unix only.
func ownBinary() bool { return false }
