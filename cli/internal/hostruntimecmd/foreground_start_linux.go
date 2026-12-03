//go:build linux

package hostruntimecmd

import (
	"errors"
	"os"
	"syscall"
)

// foregroundLockPath is the one-supervisor lock pb daemon --foreground holds for its lifetime.
var foregroundLockPath = "/run/paperboat-foreground.lock"

// lockForeground takes the one-supervisor lock. held is false when another supervisor has it. A /run that cannot
// hold the file (a non-root user, a read-only root) skips the lock.
func lockForeground() (lock *os.File, held bool, err error) {
	file, err := os.OpenFile(foregroundLockPath, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, true, nil
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, true, nil
	}
	return file, true, nil
}

// foregroundRunning reports another supervisor holding the lock: a pairing then starts no second one.
func foregroundRunning() bool {
	lock, held, _ := lockForeground()
	if lock != nil {
		lock.Close()
	}
	return !held
}
