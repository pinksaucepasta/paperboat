//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

func ownerOnlyRegularFile(path string, info os.FileInfo) bool {
	return validateOwnerOnlyRegularFile(path, info) == nil
}

// validateOwnerOnlyRegularFile accepts a regular file only its owner can read or write. A file the user passes
// (--password-file and the like) may be anyone's they could read: a root job may pass a mktemp file in /tmp.
func validateOwnerOnlyRegularFile(_ string, info os.FileInfo) error {
	if info == nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errOwnerOnlyFileInvalid
	}
	return nil
}

// validateRuntimeStateFile is validateOwnerOnlyRegularFile for what the runtime publishes in its state root (its
// loopback address, control and transfer tokens, the ENV hook record): pb trusts those only when this user owns
// them, as owner_file_windows.go requires of the owner, since a 0600 file someone else owns is theirs to rewrite.
// For root, the file's directory must also be root's and not group- or world-writable, so no other user could
// have swapped the file in.
func validateRuntimeStateFile(path string, info os.FileInfo) error {
	if err := validateOwnerOnlyRegularFile(path, info); err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errOwnerOnlyFileInvalid
	}
	if os.Geteuid() != 0 {
		return nil
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return errOwnerOnlyFileInvalid
	}
	dirStat, ok := dir.Sys().(*syscall.Stat_t)
	if !ok || dirStat.Uid != 0 || dir.Mode().Perm()&0o022 != 0 {
		return errOwnerOnlyFileInvalid
	}
	return nil
}
