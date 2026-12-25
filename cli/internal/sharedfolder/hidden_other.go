//go:build !windows

package sharedfolder

import "io/fs"

// HiddenAttribute: elsewhere a leading dot hides a file.
func HiddenAttribute(fs.FileInfo) bool { return false }
