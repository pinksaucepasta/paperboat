//go:build linux || darwin

package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// openTrusted opens path with O_NOFOLLOW (a final symlink fails with ELOOP) and O_NONBLOCK (a FIFO put in its
// place does not block the open), then checks the opened descriptor: a regular file, owned by root (in user mode:
// the process itself), not writable by group or others. Its directory must be trusted the same way, so nobody but
// root could have replaced the file.
func openTrusted(path string) (*os.File, error) {
	path = filepath.Clean(path)
	if err := checkTrustedDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%s is a symbolic link", path)
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if !usermode.TrustedOwner(stat.Uid) || stat.Mode&0o022 != 0 {
		unix.Close(fd)
		return nil, fmt.Errorf("%s is not owned by root or is writable by others", path)
	}
	// Reads block normally from here on.
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func checkTrustedDir(dir string) error {
	var stat unix.Stat_t
	if err := unix.Lstat(dir, &stat); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return &os.PathError{Op: "lstat", Path: dir, Err: os.ErrNotExist}
		}
		return &os.PathError{Op: "lstat", Path: dir, Err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || !usermode.TrustedOwner(stat.Uid) || stat.Mode&0o022 != 0 {
		return fmt.Errorf("%s is not a directory owned by root and closed to others", dir)
	}
	return nil
}

// rootFileOptions owns root/ files by root:root, or by the process's own account in user mode (a container run
// with --user N cannot chown to root).
func rootFileOptions() atomicfile.Options {
	return atomicfile.Options{Mode: 0o600, OwnerUID: usermode.OwnerUID(), OwnerGID: usermode.OwnerGID()}
}
