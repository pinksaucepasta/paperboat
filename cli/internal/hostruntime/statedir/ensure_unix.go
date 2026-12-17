//go:build linux || darwin

package statedir

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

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
	if userUID != rootUID {
		if err := removeRootsUserDir(base, rootUID); err != nil {
			return err
		}
	}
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

// removeRootsUserDir removes a user/ that root owns before it is handed to a login user who is not root. Only root
// can have put anything inside it: a root shell's `pb login` or `pb config set` before any install writes there as
// root. Chowned over, the root-owned config/ inside stayed unreadable to the login user, and root's sign-in is not
// that user's to inherit.
func removeRootsUserDir(base, rootUID int) error {
	var stat unix.Stat_t
	err := unix.Fstatat(base, "user", &stat, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "lstat", Path: UserDir(), Err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || int(stat.Uid) != rootUID {
		return nil // ensureDir refuses what is not a directory
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := RemoveTreeOnDevice(ctx, UserDir()); err != nil {
		return fmt.Errorf("removing the Paperboat state root made in %s before the install: %w", UserDir(), err)
	}
	fmt.Fprintf(os.Stderr, "paperboat: removed %s: root made it before the install, and the login user is another account\n", UserDir())
	return nil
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

// openBaseDir creates path and opens it without following a final symlink. Outside user mode its ancestors are
// walked and created by descriptor (openSystemDir); in user mode they are made with MkdirAll.
func openBaseDir(path string, uid, gid int, mode uint32) (int, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return -1, fmt.Errorf("state directory %q is not absolute", path)
	}
	parentPath := filepath.Dir(path)
	var parent int
	var err error
	if usermode.Enabled() {
		if err := os.MkdirAll(parentPath, 0o755); err != nil {
			return -1, err
		}
		if parent, err = unix.Open(parentPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err != nil {
			return -1, &os.PathError{Op: "open", Path: parentPath, Err: err}
		}
	} else if parent, err = openSystemDir(parentPath, true); err != nil {
		// Every system ancestor (/var/lib, /run, /Library/Application Support) is root's and closed to others (D10).
		return -1, err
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

// RemoveTreeOnDevice removes path and everything below it on its parent's filesystem, by directory descriptor and
// never through a link (a link or hard link is removed, not its target). A mount, at path itself or inside it (a
// login user's FUSE mount), is left in place and named in the error: unmount it first. It stops when ctx ends, so a
// caller bounds the work a huge tree can cost.
func RemoveTreeOnDevice(ctx context.Context, path string) error {
	path = filepath.Clean(path)
	parent, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: filepath.Dir(path), Err: err}
	}
	defer unix.Close(parent)
	var top, home unix.Stat_t
	if err := unix.Fstat(parent, &home); err != nil {
		return &os.PathError{Op: "stat", Path: filepath.Dir(path), Err: err}
	}
	if err := unix.Fstatat(parent, filepath.Base(path), &top, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	return removeAt(ctx, parent, filepath.Base(path), path, top, uint64(home.Dev), 0)
}

// removeTreeDepth bounds the walk; removeBatch bounds the names read from one directory at a time.
const (
	removeTreeDepth = 64
	removeBatch     = 1024
)

func removeAt(ctx context.Context, dir int, name, path string, listed unix.Stat_t, device uint64, depth int) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("removing %s stopped: %w", path, err)
	}
	if listed.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unlinkAt(dir, name, path, 0)
	}
	if uint64(listed.Dev) != device {
		return fmt.Errorf("%s is another filesystem mounted inside Paperboat's state: unmount it first", path)
	}
	if depth > removeTreeDepth {
		return fmt.Errorf("%s is nested too deeply", path)
	}
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if opened.Ino != listed.Ino || opened.Dev != listed.Dev {
		return fmt.Errorf("%s changed while it was being removed", path)
	}
	listing, err := unix.Dup(fd)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(listing), path)
	defer file.Close()
	var result error
	for {
		names, err := file.Readdirnames(removeBatch)
		for _, child := range names {
			var entry unix.Stat_t
			if err := unix.Fstatat(fd, child, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if !errors.Is(err, unix.ENOENT) {
					result = errors.Join(result, &os.PathError{Op: "lstat", Path: filepath.Join(path, child), Err: err})
				}
				continue
			}
			if err := removeAt(ctx, fd, child, filepath.Join(path, child), entry, device, depth+1); err != nil {
				if ctx.Err() != nil {
					return err
				}
				result = errors.Join(result, err)
			}
		}
		if errors.Is(err, io.EOF) || err == nil && len(names) == 0 {
			break
		}
		if err != nil {
			return errors.Join(result, &os.PathError{Op: "readdir", Path: path, Err: err})
		}
	}
	if result != nil {
		return result
	}
	return unlinkAt(dir, name, path, unix.AT_REMOVEDIR)
}

func unlinkAt(dir int, name, path string, flags int) error {
	if err := unix.Unlinkat(dir, name, flags); err != nil && !errors.Is(err, unix.ENOENT) {
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}
