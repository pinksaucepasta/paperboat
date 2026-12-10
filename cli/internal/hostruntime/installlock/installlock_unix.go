//go:build !windows

package installlock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// path is beside the run directory, in a root-only directory that always exists (/run on Linux, /var/run on macOS):
// never inside statedir.Base() or RunDir(), which a first install creates and uninstall removes.
func path() string { return filepath.Join(filepath.Dir(statedir.RunDir()), "paperboat-install.lock") }

// try returns the release function, nil and nil when another process holds the lock, or the error.
func try() (func() error, error) {
	file, err := os.OpenFile(path(), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the Paperboat install lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, fmt.Errorf("locking %s: %w", path(), err)
	}
	return file.Close, nil // closing the only descriptor releases the lock
}
