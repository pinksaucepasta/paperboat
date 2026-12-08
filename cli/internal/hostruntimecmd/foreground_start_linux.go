//go:build linux

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// foregroundLockPath overrides the one-supervisor lock's path in tests; empty means the invoking user's state
// directory (foregroundDirs), so root and every --user uid each get their own lock on their own state.
var foregroundLockPath = ""

// lockForeground takes the one-supervisor lock. held is false when another supervisor has it. A state directory
// that cannot hold the file skips the lock.
func lockForeground() (lock *os.File, held bool, err error) {
	path := foregroundLockPath
	if path == "" {
		state, _, err := foregroundDirs(os.Getenv)
		if err != nil {
			return nil, true, nil
		}
		if err := os.MkdirAll(state, 0o700); err != nil {
			return nil, true, nil
		}
		path = filepath.Join(state, "supervisor.lock")
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, true, nil
	}
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	// A container-mode probe holds LOCK_SH for an instant (foregroundSupervisorSeen): retry briefly before
	// calling that a running supervisor.
	for deadline := time.Now().Add(50 * time.Millisecond); errors.Is(err, syscall.EWOULDBLOCK) && time.Now().Before(deadline); {
		<-time.After(5 * time.Millisecond)
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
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

// foregroundSupervisorSeen is foregroundRunning without creating anything: a computer that never ran
// pb daemon --foreground (every system install) has no lock file, and the probe must not add one.
func foregroundSupervisorSeen() bool {
	path := foregroundLockPath
	if path == "" {
		state, _, err := foregroundDirs(os.Getenv)
		if err != nil {
			return false
		}
		path = filepath.Join(state, "supervisor.lock")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return false
}
