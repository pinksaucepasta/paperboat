//go:build !windows

package rootupdate

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// openSupplied opens path without following a final link (O_NOFOLLOW) and without blocking on a pipe (O_NONBLOCK).
// The directories above it must be held by root (so nobody can swap one for a link after the check), and the opened
// file, not the name, must be owned by root or the daemon's own owner, not writable by group or others, and have
// no second name and no extended access list. It must be on a local file system: Linux looks the path up in
// mountinfo before touching it (checkMount), and the opened handle's file system is checked too
// (checkLocalFileSystem). A FUSE or network file could stall every read, as root (snapshotSupplied bounds that). Errors never name the path: they reach
// last.json, which every local account can read.
func openSupplied(path string) (*os.File, error) {
	if path != filepath.Clean(path) || !filepath.IsAbs(path) {
		return nil, errors.New("the path is not clean and absolute")
	}
	if err := checkMount(path); err != nil {
		return nil, err
	}
	// Links in the path itself (macOS /tmp, /var) are resolved once, and only when root owns them; the resolved
	// directories are what is checked.
	if err := checkLinkOwners(filepath.Dir(path), usermode.TrustedOwner); err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	if err := checkAncestors(dir); err != nil {
		return nil, err
	}
	resolved := filepath.Join(dir, filepath.Base(path))
	if err := checkMount(resolved); err != nil { // a root-owned link may lead onto another mount
		return nil, err
	}
	file, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if err := checkLocalFileSystem(file); err != nil {
		file.Close()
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
		err = errors.New("the file is not owned by root")
	case info.Mode().Perm()&0o022 != 0:
		err = errors.New("the file is writable by others")
	case stat.Nlink != 1:
		err = errors.New("the file has more than one name")
	case hasExtendedACL(resolved):
		err = errors.New("the file has an extended access list that may let others write it")
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// checkLinkOwners requires every link among dir and the directories above it to be owned by a trusted account: a
// link someone else owns could point the path anywhere before it is resolved.
func checkLinkOwners(dir string, trusted func(uint32) bool) error {
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok || !trusted(stat.Uid) {
				return errors.New("a link in the path above the file is not owned by root")
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// checkAncestors requires every directory from dir up to / to be a directory owned by root or the daemon's owner,
// closed to group and others or sticky (a root-owned directory in /tmp cannot be renamed by anyone else), and
// without an extended access list.
func checkAncestors(dir string) error {
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() || !ok || !usermode.TrustedOwner(stat.Uid) {
			return errors.New("a directory above the file is not a directory owned by root")
		}
		if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return errors.New("a directory above the file is writable by others")
		}
		if hasExtendedACL(dir) {
			return errors.New("a directory above the file has an extended access list that may let others write it")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}
