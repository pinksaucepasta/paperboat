//go:build linux || darwin

package statedir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownerpath"
)

// openTrusted opens path with O_NOFOLLOW (a final symlink fails with ELOOP) and O_NONBLOCK (a FIFO put in its
// place does not block the open), then checks the opened descriptor: a regular file, owned by root (in user mode:
// the process itself), not writable by group or others. Its directory must be trusted the same way, so nobody but
// root could have replaced the file. Outside user mode every ancestor is checked too (openSystemDir) and the file is
// opened from that walk's descriptor.
func openTrusted(path string) (*os.File, error) {
	path = filepath.Clean(path)
	// The folder's own check first: its CustodyError is the remedy callers show.
	if err := checkTrustedDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	dir, name := unix.AT_FDCWD, path
	if !usermode.Enabled() {
		var err error
		if dir, err = openSystemDir(filepath.Dir(path), false); err != nil {
			return nil, err
		}
		defer unix.Close(dir)
		name = filepath.Base(path)
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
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

const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// systemRoot is where openSystemDir's walk starts; tests point it at a directory they own.
var systemRoot = "/"

// openSystemDir opens dir by descriptor from /, refusing it unless every component, dir included, is owned by root
// (trustedOwner in tests) and closed to group and others; a root-owned sticky directory such as /tmp passes, since
// what is made in it is checked by owner. A link is followed only from a directory that passed (so only root put it
// there) and its target is walked again (macOS's /var -> private/var). create makes missing components 0755. The
// walk is the old lifecycle lock's (5de27f71b6 service/transaction_lock_unix.go).
func openSystemDir(dir string, create bool) (int, error) {
	if !filepath.IsAbs(dir) {
		return -1, fmt.Errorf("%q is not an absolute path", dir)
	}
	path := filepath.Clean(dir)
	for hops := 0; hops < 8; hops++ {
		fd, link, err := walkSystemDir(path, create)
		if link == "" {
			return fd, err
		}
		path = link
	}
	return -1, fmt.Errorf("%s: too many links on the way", dir)
}

// walkSystemDir is one pass of openSystemDir: the opened directory, or the path to walk again after a link.
func walkSystemDir(path string, create bool) (int, string, error) {
	rel, err := filepath.Rel(systemRoot, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return -1, "", fmt.Errorf("%s is not below %s", path, systemRoot)
	}
	fd, err := unix.Open(systemRoot, dirFlags, 0)
	if err != nil {
		return -1, "", &os.PathError{Op: "open", Path: systemRoot, Err: err}
	}
	current := systemRoot
	parts := strings.Split(rel, "/")
	for index := 0; ; index++ {
		if refused := systemDirCustody(fd, current); refused != nil {
			unix.Close(fd)
			return -1, "", refused
		}
		for index < len(parts) && (parts[index] == "" || parts[index] == ".") {
			index++
		}
		if index == len(parts) {
			return fd, "", nil
		}
		name := parts[index]
		next, err := unix.Openat(fd, name, dirFlags, 0)
		if errors.Is(err, unix.ENOENT) && create {
			if err = unix.Mkdirat(fd, name, 0o755); err == nil || errors.Is(err, unix.EEXIST) {
				next, err = unix.Openat(fd, name, dirFlags, 0)
			}
		}
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			buf := make([]byte, 4096)
			n, linkErr := unix.Readlinkat(fd, name, buf)
			unix.Close(fd)
			if linkErr != nil {
				return -1, "", &CustodyError{Path: filepath.Join(current, name), Folder: true, Type: fs.ModeIrregular}
			}
			target := string(buf[:n])
			if !filepath.IsAbs(target) {
				target = filepath.Join(current, target)
			}
			return -1, filepath.Join(append([]string{target}, parts[index+1:]...)...), nil
		}
		unix.Close(fd)
		current = filepath.Join(current, name)
		if errors.Is(err, unix.ENOENT) {
			return -1, "", &os.PathError{Op: "open", Path: current, Err: os.ErrNotExist}
		}
		if err != nil {
			return -1, "", &os.PathError{Op: "open", Path: current, Err: err}
		}
		fd = next
	}
}

// systemDirCustody is the CustodyError for the opened directory fd when it is not owned by root (or trustedOwner)
// or is writable by group or others without being root's sticky directory (or, for group write, root's folder with a
// root-only group); nil when it passes.
func systemDirCustody(fd int, path string) error {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	sticky := stat.Uid == 0 && stat.Mode&unix.S_ISVTX != 0
	// Group write is root's own when root owns the folder and only root is in its group (macOS's /private/var/run).
	writers := uint32(stat.Mode) & 0o022
	if stat.Uid == 0 && ownerpath.RootOnlyGroup(stat.Gid) {
		writers &= 0o002
	}
	refused := CustodyError{Path: path, Folder: true, WrongOwner: stat.Uid != 0 && !trustedOwner(stat.Uid), OpenToOthers: writers != 0 && !sticky}
	if refused.WrongOwner || refused.OpenToOthers {
		return &refused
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

// rootFileOptions owns root/ files by root:root, or by the process's own account in user mode (a container run
// with --user N cannot chown to root).
func rootFileOptions() atomicfile.Options {
	return atomicfile.Options{Mode: 0o600, OwnerUID: usermode.OwnerUID(), OwnerGID: usermode.OwnerGID()}
}

// SetTrustedOwnerForTest replaces which owners the trusted reads accept, for tests only.
func SetTrustedOwnerForTest(trusted func(uid uint32) bool) (restore func()) {
	old := trustedOwner
	trustedOwner = trusted
	return func() { trustedOwner = old }
}
