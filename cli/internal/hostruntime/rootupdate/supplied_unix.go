//go:build !windows

package rootupdate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// openSupplied opens path without following a final link (O_NOFOLLOW) and without blocking on a pipe (O_NONBLOCK).
// The folders above it are resolved and checked from / down (walkTrusted): each must be held by root (so nobody can
// swap one for a link after the check), and nothing below a folder, link or mount point another account controls is
// ever looked at. The opened file, not the name, must be owned by root or the daemon's own owner, not writable by
// group or others, and have no second name and no extended access list. It must be on a local file system: the mounts
// on the way are looked up without asking them (systemMounts), and the opened handle's file system is checked too
// (checkLocalFileSystem). A FUSE or network file could still stall a read, as root (snapshotSupplied bounds that).
// Errors never name the path: they reach last.json, which every local account can read.
func openSupplied(path string) (*os.File, error) {
	if path != filepath.Clean(path) || !filepath.IsAbs(path) {
		return nil, errors.New("the path is not clean and absolute")
	}
	mounts := systemMounts()
	dir, err := walkTrusted(filepath.Dir(path), mounts, usermode.TrustedOwner)
	if err != nil {
		return nil, err
	}
	resolved := filepath.Join(dir, filepath.Base(path))
	if kind := remoteMountAt(mounts, resolved); kind != "" { // a file can be a mount point too (a bind mount)
		return nil, remoteFileSystemError(kind)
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

// lstat is os.Lstat; tests record which paths the custody walk looks at.
var lstat = os.Lstat

// maxLinks bounds the links one path may lead through (the kernel's own limit is 40).
const maxLinks = 40

// mount is one mounted file system: where it is mounted and its type.
type mount struct{ point, kind string }

// walkTrusted resolves dir from / one component at a time and returns it with every link replaced by its target. A
// component is looked at only once its parent is trusted, and is trusted only as a folder (checkFolder) or as a link
// owned by trustedLink whose target is then walked the same way (at most maxLinks). Before a component is looked at,
// a network or user-served file system mounted there (mounts) is refused. So the walk never looks below another
// account's folder, link or mount point, and never asks a stalled FUSE daemon or share anything.
//
// Known limit (availability only): the mount table is read once, before the walk. A file system mounted afterwards on
// a folder the walk then looks at (a login user's FUSE mount on a folder they own in a sticky root folder such as
// /tmp, or an autofs mount the path itself triggers) is not refused, and its stall blocks the reader. The update's
// deadline still ends the request, the update lock is released, and further --from installs are refused with
// ErrSuppliedStuck until that file system answers or the service restarts. Nothing is installed from it.
func walkTrusted(dir string, mounts []mount, trustedLink func(uint32) bool) (string, error) {
	info, err := lstat("/")
	if err != nil {
		return "", err
	}
	if err := checkFolder("/", info); err != nil {
		return "", err
	}
	resolved, pending, links := "/", strings.Split(dir, "/"), 0
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, name)
		if kind := remoteMountAt(mounts, next); kind != "" {
			return "", remoteFileSystemError(kind)
		}
		info, err := lstat(next)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if err := checkFolder(next, info); err != nil {
				return "", err
			}
			resolved = next
			continue
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !trustedLink(stat.Uid) {
			return "", errors.New("a link in the path above the file is not owned by root")
		}
		if links++; links > maxLinks {
			return "", errors.New("the path above the file leads through too many links")
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		pending = append(strings.Split(target, "/"), pending...)
	}
	return resolved, nil
}

// checkFolder requires a folder above the file to be a directory owned by root or the daemon's owner, closed to
// group and others or sticky (a root-owned folder in /tmp cannot be renamed by anyone else), and without an extended
// access list.
func checkFolder(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || !usermode.TrustedOwner(stat.Uid) {
		return errors.New("a directory above the file is not a directory owned by root")
	}
	if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
		return errors.New("a directory above the file is writable by others")
	}
	if hasExtendedACL(path) {
		return errors.New("a directory above the file has an extended access list that may let others write it")
	}
	return nil
}

// remoteMountAt is the type of the network or user-served file system mounted at point ("" when none is): the last
// mount at a point hides the earlier ones.
func remoteMountAt(mounts []mount, point string) string {
	kind := ""
	for _, m := range mounts {
		if samePoint(m.point, point) {
			kind = m.kind
		}
	}
	if remoteMountType(kind) {
		return kind
	}
	return ""
}

func remoteFileSystemError(kind string) error {
	return fmt.Errorf("the file is on a %s file system; copy it to a local disk first", kind)
}
