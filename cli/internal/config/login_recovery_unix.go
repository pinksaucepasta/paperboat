//go:build !windows

package config

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// repairOwnDirectory makes one of Paperboat's own credential directories usable again: an owner directory
// with the wrong mode is set to 0700; anything else in its place (another owner, a file, a link) is moved
// aside so a new one can be created. A missing directory is fine.
func repairOwnDirectory(path string) error {
	if path == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if ok && info.IsDir() && stat.Uid == uint32(os.Getuid()) {
		if info.Mode().Perm() != 0o700 {
			return os.Chmod(path, 0o700)
		}
		return nil
	}
	return os.Rename(path, fmt.Sprintf("%s.replaced-%d", path, time.Now().UnixNano()))
}
