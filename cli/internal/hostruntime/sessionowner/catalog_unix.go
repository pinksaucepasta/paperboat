//go:build linux || darwin

package sessionowner

import (
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

func unixDirectory(path string, uid int, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return catalogFailure(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	// The sessions catalog lives in the login user's own runtime state (statedir.RuntimeDir()): a directory of this
	// account is as trusted as a root one; another account's is not.
	if !ok {
		return ErrInvalid
	}
	trusted := stat.Uid == uint32(uid) || uid == 0 && (usermode.TrustedOwner(stat.Uid) || stat.Uid == uint32(os.Geteuid()))
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !trusted || info.Mode().Perm()&mode != 0 {
		return ErrInvalid
	}
	return nil
}
func checkCatalogRoot(path string, _ string) error {
	for current := path; ; current = filepath.Dir(current) {
		if current != path && usermode.Enabled() && rootStickyDirectory(current) {
			// User mode keeps its sockets under /tmp/paperboat-<uid> when there is no XDG_RUNTIME_DIR: a root-owned
			// sticky directory is a safe parent (no one else can replace the user's own 0700 directory in it).
			if filepath.Dir(current) == current {
				break
			}
			continue
		}
		if err := unixDirectory(current, 0, 0022); err != nil {
			return err
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	return nil
}
func prepareCatalogRoot(path string, _ Descriptor) error {
	if err := checkCatalogRoot(filepath.Dir(path), ""); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return catalogFailure(err)
	}
	return checkCatalogRoot(path, "")
}

// prepareSessionsCatalog makes the sessions catalog, the login user's own owner-only directory.
func prepareSessionsCatalog(Descriptor) error { return os.MkdirAll(SessionsCatalogRoot(), 0o700) }

func writeSessionsDescriptor(path string, body []byte, _ Descriptor) error {
	return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

func writeCatalogDescriptor(path string, body []byte, _ Descriptor) error {
	return atomicfile.Write(path, body, atomicfile.Options{Mode: 0644, OwnerUID: usermode.OwnerUID(), OwnerGID: usermode.OwnerGID()})
}
func verifyCatalogExecutable(d Descriptor) error {
	info, err := os.Lstat(d.Executable)
	if err != nil {
		return catalogFailure(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || !usermode.TrustedOwner(stat.Uid) || info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0111 == 0 {
		return ErrInvalid
	}
	if err := checkCatalogRoot(filepath.Dir(d.Executable), ""); err != nil {
		return err
	}
	return d.Source.Verify(d.Executable)
}
func prepareCatalogCapability(d Descriptor) error {
	if err := prepareUnixStoreDirectories(d); err != nil {
		return err
	}
	if info, err := os.Lstat(d.TokenPath()); err == nil {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || stat.Uid != uint32(d.UID) || info.Mode().Perm() != 0600 || info.Size() != 43 {
			return ErrInvalid
		}
		_, err := ReadCapability(d)
		return err
	} else if !errors.Is(err, os.ErrNotExist) {
		return catalogFailure(err)
	}
	body, err := newCapability()
	if err != nil {
		return err
	}
	return atomicfile.Write(d.TokenPath(), body, atomicfile.Options{Mode: 0600, OwnerUID: d.UID, OwnerGID: d.GID})
}

func prepareUnixStoreDirectories(d Descriptor) (resultErr error) {
	root, err := unix.Open(d.RuntimeRoot, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return catalogFailure(err)
	}
	defer func() { resultErr = errors.Join(resultErr, unix.Close(root)) }()
	var stat unix.Stat_t
	if err := unix.Fstat(root, &stat); err != nil {
		return err
	}
	if stat.Uid != uint32(d.UID) || stat.Mode&0077 != 0 {
		return ErrInvalid
	}
	current := root
	for _, name := range []string{"session-owners", d.Generation} {
		if err := unix.Mkdirat(current, name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
			return err
		}
		next, err := unix.Openat(current, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer func(fd int) { resultErr = errors.Join(resultErr, unix.Close(fd)) }(next)
		if err := unix.Fstat(next, &stat); err != nil {
			return err
		}
		if stat.Uid != uint32(d.UID) && stat.Uid != 0 || stat.Mode&0077 != 0 {
			return ErrInvalid
		}
		if err := unix.Fchown(next, d.UID, d.GID); err != nil {
			return err
		}
		current = next
	}
	return nil
}

func rootStickyDirectory(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSticky == 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0
}
