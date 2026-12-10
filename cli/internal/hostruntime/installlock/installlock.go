// Package installlock is the one machine-wide lock held by everything that replaces the installed pb, its install
// record or its service: pb install and pb uninstall (hostinstall) and paperboatd's updater (rootupdate). The
// operating system releases it when its holder dies, so a killed install never leaves it held.
package installlock

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
)

// ErrBusy means another install, uninstall or update holds the lock. Nothing was changed.
var ErrBusy = errors.New("another Paperboat install or update is running on this computer; wait for it to finish, then run the command again")

const (
	poll     = 25 * time.Millisecond
	fileName = "paperboat-install.lock"
)

// testDir, set by SetForTest, puts the lock in a file there on every system.
var testDir string

// SetForTest puts the lock in a file in dir on every system and returns the restore function. Packages whose tests
// reach the lock call it from TestMain, so none of their tests needs root or, on Windows, an elevated process.
func SetForTest(dir string) (restore func()) {
	previous := testDir
	testDir = dir
	return func() { testDir = previous }
}

// Try takes the lock, or returns ErrBusy at once: an install or uninstall refuses, its user reruns it.
func Try() (release func() error, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return Wait(ctx)
}

// Wait takes the lock, waiting until ctx ends; then ErrBusy.
func Wait(ctx context.Context) (release func() error, err error) {
	for {
		if release, err = try(); err != nil || release != nil {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ErrBusy
		case <-time.After(poll):
		}
	}
}

// try returns the release function, nil and nil when another process holds the lock, or the error.
func try() (func() error, error) {
	if testDir != "" {
		return tryFile(filepath.Join(testDir, fileName))
	}
	return tryMachine()
}

// tryFile is one attempt at the file lock at path (created 0600, never through a link on Unix).
func tryFile(path string) (func() error, error) {
	once, cancel := context.WithCancel(context.Background())
	cancel()
	release, err := filelock.Lock(once, path) // a held lock returns once's error after the first attempt
	if errors.Is(err, context.Canceled) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening the Paperboat install lock: %w", err)
	}
	return release, nil
}
