//go:build !windows

package sharedfolder

import "io/fs"

// HiddenAttribute is false here: only Windows has such an attribute, elsewhere a leading dot hides a file.
func HiddenAttribute(fs.FileInfo) bool { return false }
