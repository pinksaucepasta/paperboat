//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// sessionsEndpoint is under RunDir()/user, the login user's short socket directory: a socket path under the
// runtime state directory is over the 100-byte limit on macOS (/Library/Application Support/...).
func sessionsEndpoint(generation string) string {
	return filepath.Join(statedir.RunDir(), "user", "sessions", generation+".sock")
}

// prepareSessionsEndpoint makes the sockets' directory owner-only (0700) whatever the umask or an earlier run left;
// hostdproto's Listen makes the socket itself 0600.
func prepareSessionsEndpoint(d sessionowner.Descriptor) error {
	directory := filepath.Dir(d.Endpoint)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return err
	}
	// The caller holds this version's lock, so a socket here was left by an owner that ended.
	if err := os.Remove(d.Endpoint); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return d.Validate()
}

func currentSessionsAccount() (sessionsAccount, error) {
	account, err := user.Current()
	if err != nil {
		return sessionsAccount{}, err
	}
	home := account.HomeDir
	if home == "" || !filepath.IsAbs(home) {
		home = "/"
	}
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) {
		shell = "/bin/sh"
	}
	if resolved, err := filepath.EvalSymlinks(shell); err == nil {
		shell = resolved
	}
	return sessionsAccount{uid: os.Geteuid(), gid: os.Getegid(), home: filepath.Clean(home), shell: shell}, nil
}

// stopSessionsProcess asks one owner to end (SIGTERM), then kills it after the limit.
func stopSessionsProcess(ctx context.Context, pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return err
			}
			return nil
		case <-tick.C:
		}
	}
}
