//go:build !windows

package config

import (
	"errors"
	"os"
	"path/filepath"
)

func prepareSharedLockParent(path string) error {
	return os.MkdirAll(path, 0o700)
}

func createSharedLockDirectory(path string) error {
	return os.Mkdir(path, 0o700)
}

func validateSharedLockDirectory(string) error { return nil }

// writeSharedLockOwner publishes owner.json whole or not at all: a full disk or a crash leaves no empty owner. It is not
// synced: the lock means something only while its process lives, and what a power cut leaves of it is stale either way
// (sharedLockIsStale). Every credential read and write takes a lock, so the sync cost each a disk flush, 1.2 s on a slow one.
func writeSharedLockOwner(path string, data []byte) (resultErr error) {
	// Unique: a creator whose directory was taken away meanwhile must not publish the next creator's record. That left
	// owner.json naming a live process that had already failed, and no credential was readable until it exited.
	//paperboat:allow-source-policy atomic-replacement owner=runtime-auth reason=atomic-owner-publish
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, os.Remove(tmp.Name()))
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=runtime-auth reason=atomic-owner-publish
	return os.Rename(tmp.Name(), path)
}

func quarantineSharedLock(path, stalePath string) error {
	//paperboat:allow-source-policy atomic-replacement owner=runtime-auth reason=stale-lock-quarantine
	if err := os.Rename(path, stalePath); err != nil {
		return err
	}
	return os.RemoveAll(stalePath)
}

func cleanupNewSharedLock(path string) error {
	return os.Remove(path)
}
