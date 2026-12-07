//go:build darwin || linux

package service

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// prepareOperatorLogDirectory makes home/Library/Logs/Paperboat for the operator. Root writes inside a directory
// the account controls, so no step follows a symlink, and root hands over only the directories it made (or a
// Paperboat folder an earlier root step left).
func prepareOperatorLogDirectory(home string, uid, gid int) (resultErr error) {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	directory, err := unix.Open(home, flags, 0)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, unix.Close(directory)) }()
	for _, name := range []string{"Library", "Logs", "Paperboat"} {
		made := true
		if err := unix.Mkdirat(directory, name, 0o700); errors.Is(err, unix.EEXIST) {
			made = false
		} else if err != nil {
			return err
		}
		next, err := unix.Openat(directory, name, flags, 0)
		if err != nil {
			return err
		}
		previous := directory
		directory = next
		if err := unix.Close(previous); err != nil {
			return err
		}
		var info unix.Stat_t
		if err := unix.Fstat(directory, &info); err != nil {
			return err
		}
		if os.Geteuid() == 0 && uid != 0 && info.Uid == 0 && (made || name == "Paperboat") {
			if err := unix.Fchown(directory, uid, gid); err != nil {
				return err
			}
		}
	}
	return nil
}
