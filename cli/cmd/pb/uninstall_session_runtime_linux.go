//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// removeSessionOwnerRuntime removes the session owner's socket directories an install without systemd leaves in its runtime
// directory (usermode.RuntimeDir: $XDG_RUNTIME_DIR, else <tmp>/paperboat-<uid>), and that fallback directory once it
// is empty (G-07: /tmp/paperboat-4711/paperboat-session-owner-system-<generation> survived uninstall). Only real
// directories this user owns and named for the system instance are touched; a link is never followed.
func removeSessionOwnerRuntime(uid int, environ func(string) string, tempDir string) error {
	if uid == 0 {
		return nil // root's session owner lives under /run and goes with the system purge
	}
	fallback := filepath.Join(tempDir, "paperboat-"+strconv.Itoa(uid))
	bases := []string{fallback}
	if dir := environ("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		bases = append(bases, filepath.Clean(dir))
	}
	prefix := "paperboat-session-owner-system-" // the one system instance
	var result error
	for _, base := range bases {
		if !ownedRealDirectory(base, uid) {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		for _, entry := range entries {
			path := filepath.Join(base, entry.Name())
			if !strings.HasPrefix(entry.Name(), prefix) || !ownedRealDirectory(path, uid) {
				continue
			}
			if err := os.RemoveAll(path); err != nil {
				result = errors.Join(result, err)
			}
		}
	}
	if ownedRealDirectory(fallback, uid) {
		if err := os.Remove(fallback); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
			result = errors.Join(result, err)
		}
	}
	return result
}

func ownedRealDirectory(path string, uid int) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}
