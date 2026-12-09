//go:build linux || darwin

package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// dirSpec is one directory Ensure creates: its name below an already opened parent, the owner it must end with and
// its mode.
type dirSpec struct {
	name     string
	uid, gid int
	mode     uint32
}

// Ensure is paperboatd's part of the layout (root, at every start and after set-user):
//
//	Base()        root 0755
//	root/         root 0700
//	user/         login user 0700 (only the directory itself: created and fchowned by fd, nothing inside is touched)
//	RunDir()      root 0755
//	RunDir()/user login user 0700 (the host child creates the work socket there)
//
// No component is followed if it is a symbolic link: each directory is created with mkdirat and opened with
// O_NOFOLLOW relative to its already opened parent, and owner and mode are set on the opened descriptor. A
// directory owned by an account other than root or its intended owner is refused, not taken over. What is inside
// user/ is the login user's: UserDirEnsure and UserDirWipe run as that user (pb daemon __userdir).
//
// In user mode (no root) the login user is the process itself: everything is owned by it and nothing is chowned.
func Ensure(record Install) error {
	if record.LoginUser == "" {
		return errors.New("the install record names no login user")
	}
	rootUID, rootGID := usermode.OwnerUID(), usermode.OwnerGID()
	userUID, userGID := record.UID, record.GID
	if usermode.Enabled() {
		userUID, userGID = rootUID, rootGID
	}
	if userUID < 0 || userGID < 0 {
		return fmt.Errorf("the install record has no account id for %s", record.LoginUser)
	}
	base, err := openBaseDir(Base(), rootUID, rootGID, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(base)
	if err := ensureChildren(base, Base(), rootUID, []dirSpec{{"root", rootUID, rootGID, 0o700}, {"user", userUID, userGID, 0o700}}); err != nil {
		return err
	}
	run, err := openBaseDir(RunDir(), rootUID, rootGID, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(run)
	return ensureChildren(run, RunDir(), rootUID, []dirSpec{{"user", userUID, userGID, 0o700}})
}

// UserDirEnsure creates config/, runtime/ and logs/ inside user/. It runs as the login user (pb daemon __userdir
// ensure), never as root: user/ must already exist and belong to this process (Ensure made it).
func UserDirEnsure() error {
	self, group := os.Geteuid(), os.Getegid()
	user, err := openOwnDir(UserDir(), self)
	if err != nil {
		return err
	}
	defer unix.Close(user)
	return ensureChildren(user, UserDir(), self, []dirSpec{
		{"config", self, group, 0o700}, {"runtime", self, group, 0o700}, {"logs", self, group, 0o700},
	})
}

// openOwnDir opens path without following a final link and requires it to be a directory owned by uid.
func openOwnDir(path string, uid int) (int, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return -1, fmt.Errorf("%s is not a directory (a link or a file is in its place)", path)
		}
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return -1, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if int(stat.Uid) != uid {
		unix.Close(fd)
		return -1, fmt.Errorf("%s belongs to uid %d, not to this account (uid %d)", path, stat.Uid, uid)
	}
	return fd, nil
}

// openBaseDir creates path (its parent must exist and is trusted as a system directory) and opens it without
// following a final symlink.
func openBaseDir(path string, uid, gid int, mode uint32) (int, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return -1, fmt.Errorf("state directory %q is not absolute", path)
	}
	parentPath := filepath.Dir(path)
	if err := os.MkdirAll(parentPath, 0o755); err != nil {
		return -1, err
	}
	parent, err := unix.Open(parentPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: parentPath, Err: err}
	}
	defer unix.Close(parent)
	return ensureDir(parent, parentPath, dirSpec{filepath.Base(path), uid, gid, mode}, uid)
}

func ensureChildren(parent int, parentPath string, rootUID int, specs []dirSpec) error {
	for _, spec := range specs {
		fd, err := ensureDir(parent, parentPath, spec, rootUID)
		if err != nil {
			return err
		}
		unix.Close(fd)
	}
	return nil
}

// ensureDir creates parent/name if missing, opens it without following a symlink, refuses an owner other than root
// or the expected owner, then sets owner and mode on the descriptor. The caller closes the returned descriptor.
func ensureDir(parent int, parentPath string, spec dirSpec, rootUID int) (int, error) {
	path := filepath.Join(parentPath, spec.name)
	if err := unix.Mkdirat(parent, spec.name, spec.mode); err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	fd, err := unix.Openat(parent, spec.name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return -1, fmt.Errorf("%s is not a directory (a link or a file is in its place); remove it and try again", path)
		}
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return -1, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	owner := int(stat.Uid)
	if owner != rootUID && owner != spec.uid {
		unix.Close(fd)
		return -1, fmt.Errorf("%s belongs to another account (uid %d); Paperboat does not take it over", path, owner)
	}
	if owner != spec.uid || int(stat.Gid) != spec.gid {
		if err := unix.Fchown(fd, spec.uid, spec.gid); err != nil {
			unix.Close(fd)
			return -1, &os.PathError{Op: "chown", Path: path, Err: err}
		}
	}
	if uint32(stat.Mode)&0o7777 != spec.mode {
		if err := unix.Fchmod(fd, spec.mode); err != nil {
			unix.Close(fd)
			return -1, &os.PathError{Op: "chmod", Path: path, Err: err}
		}
	}
	return fd, nil
}

// ChownToUser changes user/ and RunDir()/user to the account in to (set-user only; root). It walks user/ by
// descriptor: every directory is opened with O_NOFOLLOW relative to its parent and checked to be the entry that
// was listed, symbolic links are never followed or re-owned, and only directories and regular files with a single
// link are changed (a hard link the login user made to another file is skipped). Run Ensure afterwards.
func ChownToUser(to Install) error {
	if usermode.Enabled() {
		return nil
	}
	if to.UID < 0 || to.GID < 0 || to.LoginUser == "" {
		return fmt.Errorf("the new install record has no account id")
	}
	for _, path := range []string{UserDir(), filepath.Join(RunDir(), "user")} {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		err = chownTree(fd, path, to.UID, to.GID, 0)
		unix.Close(fd)
		if err != nil {
			return err
		}
	}
	return nil
}

// chownTreeDepth bounds the walk; user/ is never this deep.
const chownTreeDepth = 64

func chownTree(dir int, path string, uid, gid, depth int) error {
	if depth > chownTreeDepth {
		return fmt.Errorf("%s is nested too deeply", path)
	}
	if err := unix.Fchown(dir, uid, gid); err != nil {
		return &os.PathError{Op: "chown", Path: path, Err: err}
	}
	listing, err := unix.Dup(dir)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(listing), path)
	entries, err := file.ReadDir(-1)
	file.Close()
	if err != nil {
		return &os.PathError{Op: "readdir", Path: path, Err: err}
	}
	for _, entry := range entries {
		name := entry.Name()
		child := filepath.Join(path, name)
		var listed unix.Stat_t
		if err := unix.Fstatat(dir, name, &listed, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return &os.PathError{Op: "lstat", Path: child, Err: err}
		}
		switch listed.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				return &os.PathError{Op: "open", Path: child, Err: err}
			}
			if err := sameEntry(fd, listed, child); err != nil {
				unix.Close(fd)
				return err
			}
			err = chownTree(fd, child, uid, gid, depth+1)
			unix.Close(fd)
			if err != nil {
				return err
			}
		case unix.S_IFREG:
			if listed.Nlink != 1 {
				continue
			}
			fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
			if err != nil {
				return &os.PathError{Op: "open", Path: child, Err: err}
			}
			var opened unix.Stat_t
			err = unix.Fstat(fd, &opened)
			if err == nil && (opened.Mode&unix.S_IFMT != unix.S_IFREG || opened.Nlink != 1 || opened.Ino != listed.Ino || opened.Dev != listed.Dev) {
				err = fmt.Errorf("%s changed while it was re-owned", child)
			}
			if err == nil {
				err = unix.Fchown(fd, uid, gid)
			}
			unix.Close(fd)
			if err != nil {
				return &os.PathError{Op: "chown", Path: child, Err: err}
			}
		}
	}
	return nil
}

func sameEntry(fd int, listed unix.Stat_t, path string) error {
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if opened.Ino != listed.Ino || opened.Dev != listed.Dev {
		return fmt.Errorf("%s changed while it was re-owned", path)
	}
	return nil
}
