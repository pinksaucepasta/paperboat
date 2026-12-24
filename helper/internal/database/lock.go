package database

import (
	"os"
	"syscall"
)

// lockFile takes an exclusive lock on path; without wait it fails when another process holds it.
func lockFile(path string, wait bool) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(file.Fd()), how); err != nil {
		file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
