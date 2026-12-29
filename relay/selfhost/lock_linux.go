package selfhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// lockPoll is how often a waiting reader tries the lock again: its owners hold it for one state change.
const lockPoll = 100 * time.Millisecond

// BusyError is an installation whose lock another process kept for the whole wait.
type BusyError struct {
	Holder string // the process, such as "pbh (process 812)"; empty when the system does not name it
	err    error
}

func (e *BusyError) Error() string {
	holder := e.Holder
	if holder == "" {
		holder = "another process"
	}
	return holder + " is still changing this installation: " + e.err.Error()
}

func (e *BusyError) Unwrap() error { return e.err }

// waitLockState takes the state lock, waiting at most wait for the process that holds it.
func waitLockState(ctx context.Context, dir string, wait time.Duration) (*os.File, error) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	retry := time.NewTicker(lockPoll)
	defer retry.Stop()
	for {
		lock, err := lockState(dir)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, &BusyError{Holder: lockHolder(dir), err: err}
		case <-retry.C:
		}
	}
}

// lockHolder names the process /proc/locks lists for the state lock.
func lockHolder(dir string) string {
	info, err := os.Stat(filepath.Join(dir, ".selfhost.lock"))
	if err != nil {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	locks, err := os.ReadFile("/proc/locks")
	if err != nil {
		return ""
	}
	for _, pid := range lockHolderPIDs(string(locks), uint64(stat.Dev), uint64(stat.Ino)) {
		if name, err := os.ReadFile(filepath.Join("/proc", pid, "comm")); err == nil {
			return fmt.Sprintf("%s (process %s)", strings.TrimSpace(string(name)), pid)
		}
	}
	return ""
}

// lockHolderPIDs returns the PIDs /proc/locks lists for a FLOCK on dev and ino.
func lockHolderPIDs(locks string, dev, ino uint64) []string {
	target := fmt.Sprintf("%02x:%02x:%d", unix.Major(dev), unix.Minor(dev), ino)
	var pids []string
	for line := range strings.Lines(locks) {
		f := strings.Fields(line) // 1: FLOCK ADVISORY WRITE 812 08:01:4711 0 EOF
		if len(f) >= 6 && f[1] == "FLOCK" && f[5] == target {
			pids = append(pids, f[4])
		}
	}
	return pids
}

func lockState(dir string) (*os.File, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("installation directory must be absolute")
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("installation directory must be a real private directory")
	}
	fd, err := syscall.Open(filepath.Join(dir, ".selfhost.lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "installation lock")
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another self-host command is running; wait for it to finish: %w", err)
	}
	return f, nil
}
