package selfhost

import (
	"context"
	"os"
	"time"
)

// ReadConfig returns the existing installation settings under the state owner's
// lock. It never creates an installation or exposes its claims or private keys.
func ReadConfig(dir string) (Config, error) {
	lock, err := lockState(dir)
	return readLocked(dir, lock, err)
}

// WaitConfig is ReadConfig that waits at most wait while another process holds the lock; then it returns a *BusyError.
func WaitConfig(ctx context.Context, dir string, wait time.Duration) (Config, error) {
	lock, err := waitLockState(ctx, dir, wait)
	return readLocked(dir, lock, err)
}

func readLocked(dir string, lock *os.File, err error) (Config, error) {
	if err != nil {
		return Config{}, err
	}
	defer lock.Close()
	existing, err := load(dir)
	if err != nil {
		return Config{}, err
	}
	return existing.Config, nil
}
