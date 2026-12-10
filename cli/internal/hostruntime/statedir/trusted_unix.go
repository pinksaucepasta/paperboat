//go:build linux || darwin

package statedir

import (
	"errors"
	"io/fs"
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
			return nil, &CustodyError{Path: path, Type: fs.ModeSymlink}
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if refused := custody(path, false, stat, unix.S_IFREG); refused != nil {
		unix.Close(fd)
		return nil, refused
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
	if refused := custody(dir, true, stat, unix.S_IFDIR); refused != nil {
		return refused
	}
	return nil
}

// custody is the CustodyError for stat when it is not of type want, owned by a trusted account and closed to
// group and others; nil when it is.
func custody(path string, folder bool, stat unix.Stat_t, want uint32) *CustodyError {
	refused := CustodyError{Path: path, Folder: folder, WrongOwner: !trustedOwner(stat.Uid), OpenToOthers: stat.Mode&0o022 != 0}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFDIR:
		refused.Type = fs.ModeDir
	case unix.S_IFLNK:
		refused.Type = fs.ModeSymlink
	default:
		refused.Type = fs.ModeIrregular
	}
	if uint32(stat.Mode)&unix.S_IFMT == want && !refused.WrongOwner && !refused.OpenToOthers {
		return nil
	}
	return &refused
}

// trustedOwner is usermode.TrustedOwner; tests replace it (SetTrustedOwnerForTest) to run the checks unprivileged.
var trustedOwner = usermode.TrustedOwner

// SetTrustedOwnerForTest replaces which owners the trusted reads accept, for tests only.
func SetTrustedOwnerForTest(trusted func(uid uint32) bool) (restore func()) {
	old := trustedOwner
	trustedOwner = trusted
	return func() { trustedOwner = old }
}

// rootFileOptions owns root/ files by root:root, or by the process's own account in user mode (a container run
// with --user N cannot chown to root).
func rootFileOptions() atomicfile.Options {
	return atomicfile.Options{Mode: 0o600, OwnerUID: usermode.OwnerUID(), OwnerGID: usermode.OwnerGID()}
}
