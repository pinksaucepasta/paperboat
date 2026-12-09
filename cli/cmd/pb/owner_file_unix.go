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

// validateOwnerOnlyRegularFile accepts a regular file only this user can read or write and that this user owns
// (as owner_file_windows.go requires of the file's owner): a 0600 file someone else owns is theirs to rewrite. For
// root, the file's directory must also be root's and not group- or world-writable, so no other user could have
// swapped the file in.
func validateOwnerOnlyRegularFile(path string, info os.FileInfo) error {
	if info == nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errOwnerOnlyFileInvalid
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errOwnerOnlyFileInvalid
	}
	if os.Geteuid() != 0 || path == "" {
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
