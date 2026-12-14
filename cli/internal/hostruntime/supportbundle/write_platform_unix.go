//go:build !windows

package supportbundle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func validatePlatformOutputPath(outputPath string) (err error) {
	parentFD, err := openOutputParent(outputPath)
	if err != nil {
		return outputError(ErrorInvalidOutput, "write support bundle", err.Error(), err)
	}
	defer func() { err = retainCleanup(err, unix.Close(parentFD)) }()

	var stat unix.Stat_t
	err = unix.Fstatat(parentFD, filepath.Base(outputPath), &stat, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil {
		if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
			return outputError(ErrorOutputSymlink, "write support bundle", outputPath+" is a symbolic link; name a new file", nil)
		}
		return outputError(ErrorOutputExists, "write support bundle", outputPath+" already exists; name a new file", nil)
	}
	if !errors.Is(err, unix.ENOENT) {
		return outputError(ErrorInvalidOutput, "write support bundle", fmt.Sprintf("%s: %v", outputPath, err), err)
	}
	return nil
}

// maxOutputSymlinks bounds the system links one walk follows (Linux's MAXSYMLINKS).
const maxOutputSymlinks = 40

// openOutputParent walks from the filesystem root one component at a time, as systemd's chase() does
// (src/basic/chase.c, CHASE_SAFE). O_NOFOLLOW closes both the ancestor-symlink and parent-swap races, while the
// returned descriptor pins the verified directory for creation and publish. The only links it follows are system
// links (systemLinkTarget, e.g. macOS's /tmp, /var and /etc), whose targets are walked the same way.
func openOutputParent(outputPath string) (int, error) {
	current, err := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("opening /: %w", err)
	}
	currentPath, links := string(filepath.Separator), 0
	todo := strings.Split(filepath.Dir(outputPath), string(filepath.Separator))
	for len(todo) > 0 {
		component := todo[0]
		todo = todo[1:]
		if component == "" || component == "." {
			continue
		}
		componentPath := filepath.Join(currentPath, component)
		next, openErr := unix.Openat(current, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if openErr == nil {
			if closeErr := unix.Close(current); closeErr != nil {
				return -1, errors.Join(fmt.Errorf("closing %s: %w", currentPath, closeErr), unix.Close(next))
			}
			current, currentPath = next, componentPath
			continue
		}
		target, linkErr := systemLinkTarget(current, component, componentPath, openErr)
		if linkErr == nil && links >= maxOutputSymlinks {
			linkErr = fmt.Errorf("%s: too many levels of symbolic links", componentPath)
		}
		if linkErr != nil {
			return -1, errors.Join(linkErr, unix.Close(current))
		}
		links++
		if filepath.IsAbs(target) {
			root, rootErr := unix.Open(string(filepath.Separator), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if rootErr != nil {
				return -1, errors.Join(fmt.Errorf("opening /: %w", rootErr), unix.Close(current))
			}
			if closeErr := unix.Close(current); closeErr != nil {
				return -1, errors.Join(fmt.Errorf("closing %s: %w", currentPath, closeErr), unix.Close(root))
			}
			current, currentPath = root, string(filepath.Separator)
		}
		todo = append(strings.Split(target, string(filepath.Separator)), todo...)
	}
	return current, nil
}

// systemLinkTarget returns the target of the link name in dirFD when only root could have made it and only root can
// replace it: the link and its folder are owned by root and the folder is not writable by group or others. Any other
// link (one an ordinary user could create or swap) is refused; a name that is not a link returns openErr.
func systemLinkTarget(dirFD int, name, path string, openErr error) (string, error) {
	var link unix.Stat_t
	if err := unix.Fstatat(dirFD, name, &link, unix.AT_SYMLINK_NOFOLLOW); err != nil || link.Mode&unix.S_IFMT != unix.S_IFLNK {
		if errors.Is(openErr, unix.ENOTDIR) {
			return "", fmt.Errorf("%s is not a folder", path)
		}
		return "", fmt.Errorf("%s: %w", path, openErr)
	}
	var folder unix.Stat_t
	if err := unix.Fstat(dirFD, &folder); err != nil {
		return "", fmt.Errorf("checking the folder of %s: %w", path, err)
	}
	target, err := readlinkAt(dirFD, name)
	if err != nil {
		return "", fmt.Errorf("reading the symbolic link %s: %w", path, err)
	}
	if link.Uid != 0 || folder.Uid != 0 || folder.Mode&(unix.S_IWGRP|unix.S_IWOTH) != 0 || target == "" {
		return "", fmt.Errorf("%s is a symbolic link (to %s) that an ordinary user could create or replace; use the folder it points to", path, target)
	}
	return target, nil
}

func readlinkAt(dirFD int, name string) (string, error) {
	buffer := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(dirFD, name, buffer)
	if err != nil {
		return "", err
	}
	if n >= len(buffer) {
		return "", unix.ENAMETOOLONG
	}
	return string(buffer[:n]), nil
}

func (b *Builder) writeAtomic(ctx context.Context, outputPath string, body []byte) (err error) {
	parentFD, err := openOutputParent(outputPath)
	if err != nil {
		return outputError(ErrorInvalidOutput, "create support bundle output", err.Error(), err)
	}
	defer func() { err = retainCleanup(err, unix.Close(parentFD)) }()

	temporaryName, temporaryFD, err := createTemporaryAt(parentFD)
	if err != nil {
		return &Error{Code: ErrorWriteFailed, Operation: "create support bundle output", Cause: err}
	}
	temporaryPath := filepath.Join(filepath.Dir(outputPath), temporaryName)
	temporary := os.NewFile(uintptr(temporaryFD), temporaryPath)
	if temporary == nil {
		return &Error{Code: ErrorWriteFailed, Operation: "create support bundle output", Cause: errors.Join(os.ErrInvalid, unix.Close(temporaryFD), unix.Unlinkat(parentFD, temporaryName, 0))}
	}
	defer func() {
		if temporary != nil {
			err = retainCleanup(err, temporary.Close())
		}
		if cleanup := unix.Unlinkat(parentFD, temporaryName, 0); cleanup != nil && cleanup != unix.ENOENT {
			err = retainCleanup(err, cleanup)
		}
	}()

	if err := writeContext(ctx, temporary, body); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return &Error{Code: ErrorWriteFailed, Operation: "sync support bundle output", Cause: err}
	}
	closeErr := temporary.Close()
	temporary = nil
	if err := closeErr; err != nil {
		return &Error{Code: ErrorWriteFailed, Operation: "close support bundle output", Cause: err}
	}
	temporary = nil
	if err := ctx.Err(); err != nil {
		return contextError("write support bundle", err)
	}
	if b.beforePublish != nil {
		if err := b.beforePublish(temporaryPath); err != nil {
			return &Error{Code: ErrorWriteFailed, Operation: "publish support bundle output", Cause: err}
		}
	}
	if err := ctx.Err(); err != nil {
		return contextError("write support bundle", err)
	}
	if err := unix.Linkat(parentFD, temporaryName, parentFD, filepath.Base(outputPath), 0); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return &Error{Code: ErrorOutputExists, Operation: "publish support bundle output", Cause: err}
		}
		return &Error{Code: ErrorWriteFailed, Operation: "publish support bundle output", Cause: err}
	}
	if err := unix.Unlinkat(parentFD, temporaryName, 0); err != nil {
		return &Error{Code: ErrorWriteFailed, Operation: "remove support bundle temporary output", Cause: err}
	}
	syncParent := func(string) error { return unix.Fsync(parentFD) }
	if b.syncParent != nil {
		syncParent = b.syncParent
	}
	if err := syncParent(filepath.Dir(outputPath)); err != nil {
		return &Error{Code: ErrorWriteFailed, Operation: "sync support bundle parent", Cause: err}
	}
	return nil
}

func createTemporaryAt(parentFD int) (string, int, error) {
	for attempt := 0; attempt < temporaryCreateAttempts; attempt++ {
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			return "", -1, err
		}
		name := ".paperboat-support-bundle-" + hex.EncodeToString(random)
		fd, err := unix.Openat(parentFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return name, fd, err
	}
	return "", -1, fs.ErrExist
}
