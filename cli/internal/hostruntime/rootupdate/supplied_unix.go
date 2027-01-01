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

// openSupplied opens path without following a final link and without blocking on a pipe. Folders
// above it are checked from / down (walkTrusted) and must be held by root. The opened file must be
// owned by root or the daemon's owner, not group or other writable, with one name, no extended access
// list, and on a local file system. Errors never name the path: they reach last.json.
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

// walkTrusted resolves dir from / one component at a time, replacing links by their targets. A
// component is looked at only once its parent is trusted, and a network or user-served file system
// mounted there is refused first, so the walk never asks a stalled FUSE daemon or share.
//
// Known limit (availability only): the mount table is read once, so a later mount can stall the
// reader. The update's deadline still ends the request, and further --from installs are refused until
// it answers.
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
