//go:build !windows

package rootupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// openSupplied opens path without following a final link (O_NOFOLLOW) and without blocking on a pipe (O_NONBLOCK).
// The directories above it must be held by root (so nobody can swap one for a link after the check), and the opened
// file, not the name, must be owned by root or the daemon's own owner, not writable by group or others, and have
// no second name.
func openSupplied(path string) (*os.File, error) {
	if path != filepath.Clean(path) {
		return nil, fmt.Errorf("%s is not a clean absolute path", path)
	}
	// Links in the path itself (macOS /tmp, /var) are resolved once; the resolved directories are what is checked.
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	if err := checkAncestors(dir); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, filepath.Base(path)), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !ok || !usermode.TrustedOwner(stat.Uid):
		err = fmt.Errorf("%s is not owned by root", path)
	case info.Mode().Perm()&0o022 != 0:
		err = fmt.Errorf("%s is writable by others", path)
	case stat.Nlink != 1:
		err = fmt.Errorf("%s has more than one name", path)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// checkAncestors requires every directory from dir up to / to be owned by root or the daemon's owner and closed to
// group and others, or sticky (a root-owned directory in /tmp cannot be renamed by anyone else).
func checkAncestors(dir string) error {
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !usermode.TrustedOwner(stat.Uid) {
			return fmt.Errorf("%s is not owned by root", dir)
		}
		if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("%s is writable by others", dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}
