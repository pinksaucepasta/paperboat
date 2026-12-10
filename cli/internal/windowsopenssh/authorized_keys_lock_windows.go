//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
)

// lockAuthorizedKeys serializes the writers of the managed key files with a lock on a file inside their own folder,
// which only SYSTEM and Administrators may create files in: a named kernel object could be created first, and so
// held, by any local account.
func lockAuthorizedKeys(ctx context.Context, stateRoot string) (func(), error) {
	directory := filepath.Join(stateRoot, "authorized_keys")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	lockCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	release, err := filelock.Lock(lockCtx, filepath.Join(directory, ".lock"))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.Join(ErrQualificationEnrollment, err)
	}
	return func() { _ = release() }, nil
}
