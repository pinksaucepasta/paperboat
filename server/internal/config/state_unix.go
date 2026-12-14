//go:build unix

package config

import (
	"os"
	"syscall"
)

// openNoFollow opens a file for reading and fails on a symlink, so the checks made on the open file are about the
// file that is read, not one swapped in after an Lstat.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// ownedByUs reports whether the current user or root owns the file; anyone else could have planted it.
func ownedByUs(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == os.Geteuid() || st.Uid == 0
}
