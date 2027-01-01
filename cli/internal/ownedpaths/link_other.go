//go:build !windows

package ownedpaths

import "os"

// IsLink reports whether the entry at path leads somewhere else.
func IsLink(_ string, info os.FileInfo) (bool, error) { return info.Mode()&os.ModeSymlink != 0, nil }
