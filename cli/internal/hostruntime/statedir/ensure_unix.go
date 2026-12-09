//go:build linux || darwin

package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

// Ensure creates the state layout for the install record and repairs ownership and modes:
//
//	Base()        root 0755
//	root/         root 0700
//	user/         login user 0700, with config/ runtime/ logs/ (login user 0700)
//	RunDir()      root 0755, with user/ (login user 0755: the host child creates the work socket there)
//
// No component is followed if it is a symbolic link: every directory below the parent of Base() (and of RunDir())
// is created with mkdirat and opened with O_NOFOLLOW relative to its already opened parent, and ownership and mode
// are set on the opened descriptor, so a login user who owns user/ cannot redirect a chown of root's to another
// path. A directory owned by an account other than root or (for user/) the login user is refused, not taken over.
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
	if err := ensureChildren(base, Base(), rootUID, []dirSpec{{"root", rootUID, rootGID, 0o700}}); err != nil {
		return err
	}
	user, err := ensureDir(base, Base(), dirSpec{"user", userUID, userGID, 0o700}, rootUID)
	if err != nil {
		return err
	}
	defer unix.Close(user)
	if err := ensureChildren(user, UserDir(), rootUID, []dirSpec{
		{"config", userUID, userGID, 0o700}, {"runtime", userUID, userGID, 0o700}, {"logs", userUID, userGID, 0o700},
	}); err != nil {
		return err
	}
	run, err := openBaseDir(RunDir(), rootUID, rootGID, 0o755)
	if err != nil {
		return err
	}
	defer unix.Close(run)
	return ensureChildren(run, RunDir(), rootUID, []dirSpec{{"user", userUID, userGID, 0o755}})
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

// ChownToUser gives path, and every directory between UserDir() and path that root created, to the login user.
// A CLI running as root (sudo pb ...) that writes a file under user/ calls it after the write, so the host child,
// which runs as the login user, can read and replace it. Paths outside UserDir() are refused. Symbolic links are
// never followed: a link is re-owned itself (lchown) and the walk does not continue through it. It does nothing
// when the process is not root or in user mode.
func ChownToUser(path string) error {
	if os.Geteuid() != 0 || usermode.Enabled() {
		return nil
	}
	rel, err := userRelative(path)
	if err != nil {
		return err
	}
	record, err := ReadInstall()
	if err != nil {
		return err
	}
	if record.UID < 0 || record.GID < 0 {
		return fmt.Errorf("the install record has no account id for %s", record.LoginUser)
	}
	current := UserDir()
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		var stat unix.Stat_t
		if err := unix.Lstat(current, &stat); err != nil {
			return &os.PathError{Op: "lstat", Path: current, Err: err}
		}
		if stat.Uid == 0 {
			if err := unix.Lchown(current, record.UID, record.GID); err != nil {
				return &os.PathError{Op: "lchown", Path: current, Err: err}
			}
		}
		if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
			return nil
		}
	}
	return nil
}
