//go:build !windows

package sharedfolder

import "io/fs"

// hiddenAttribute: elsewhere a leading dot hides a file.
func hiddenAttribute(fs.FileInfo) bool { return false }
