//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// UserUmask gives the children that run the user's programs (the sessions child's terminals, the host child's
// worker and pb exec) the usual login umask, 022 as login.defs and sshd give: paperboatd itself runs with 0077
// (its unit's UMask), which they would otherwise inherit.
func UserUmask() { syscall.Umask(0o022) }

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
	account, err := usermode.CurrentAccount()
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

// stopUnlistedSessions ends this account's `daemon __sessions` processes of the pb at executable.
func stopUnlistedSessions(ctx context.Context, executable string) error {
	return stopSessionsOf(ctx, executable, os.Geteuid())
}

// stopSessionsOf ends uid's `daemon __sessions` processes of the pb at executable.
func stopSessionsOf(ctx context.Context, executable string, uid int) error {
	pids, err := hostinstall.SessionsProcesses(ctx, executable, uid)
	errs := []error{err}
	for _, pid := range pids {
		if err := stopSessionsProcess(ctx, pid); err != nil {
			errs = append(errs, fmt.Errorf("ending the terminals process %d failed: %w", pid, err))
		}
	}
	return errors.Join(errs...)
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
