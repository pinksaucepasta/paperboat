//go:build linux || darwin

package recipeenv

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

func privileged() bool { return os.Geteuid() == 0 }

// readUserFile reads one identity document from the login user's runtime directory as root: the final
// component is opened without following a link, and the opened file must be a regular single-link file
// owned by the login user (ownerUID; -1 skips), not readable or writable by group or others, within limit.
// It is only read: root never creates, chmods or rewrites anything under user/.
func readUserFile(path string, limit int64, ownerUID int) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 || info.Mode().Perm()&0o077 != 0 || info.Size() > limit {
		return nil, fmt.Errorf("%s is not a private regular file", path)
	}
	if ownerUID >= 0 && int(stat.Uid) != ownerUID {
		return nil, fmt.Errorf("%s is not owned by the login user", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("identity document too large")
	}
	return data, nil
}
