package enrollment

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"
)

const (
	identityRenewalLockPollInterval = 25 * time.Millisecond
	runtimeIdentityRenewalLockFile  = ".runtime-identity-renewal.lock"
	machineControlLockFile          = ".machine-control.lock"
)

func openRuntimeIdentityRenewalLock(stateRoot string) (*runtimeIdentityRenewalLock, error) {
	return openStateLock(stateRoot, runtimeIdentityRenewalLockFile)
}

// lockRuntimeIdentityRenewal serializes renewal across daemon and worker
// processes sharing an account's identity store.
func lockRuntimeIdentityRenewal(ctx context.Context, stateRoot string) (func() error, error) {
	return lockState(ctx, stateRoot, runtimeIdentityRenewalLockFile)
}

// LockMachineControl serializes machine-control credential mints and renewals across every Source and process
// sharing stateRoot. Each mint with a new operation supersedes the session before it, so two at once (the daemon's
// runtime attachment minting its first credential while config sync recovered the missing one, golden run
// 2026-12-17) left one holder with a credential refused as machine_not_active 30 s later.
func LockMachineControl(ctx context.Context, stateRoot string) (func() error, error) {
	return lockState(ctx, filepath.Clean(stateRoot), machineControlLockFile)
}

// lockState takes the named lock file in stateRoot, waiting until ctx ends. The lock file is persistent; deleting
// it after unlock could let concurrent callers lock different inodes.
func lockState(ctx context.Context, stateRoot, name string) (func() error, error) {
	lock, err := openStateLock(stateRoot, name)
	if err != nil {
		return nil, err
	}
	closeOnError := func(cause error) (func() error, error) {
		return nil, errors.Join(cause, lock.Close())
	}
	for {
		if err := ctx.Err(); err != nil {
			return closeOnError(err)
		}
		acquired, err := lock.Try()
		if err != nil {
			return closeOnError(err)
		}
		if acquired {
			if err := ctx.Err(); err != nil {
				return closeOnError(err)
			}
			var once sync.Once
			var closeErr error
			return func() error {
				once.Do(func() { closeErr = lock.Close() })
				return closeErr
			}, nil
		}
		timer := time.NewTimer(identityRenewalLockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return closeOnError(ctx.Err())
		case <-timer.C:
		}
	}
}
