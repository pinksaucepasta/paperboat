//go:build windows

package agentskill

import "io/fs"

// ownedByCaller: the profile comes from the caller's own account, and Windows may record Administrators as its owner.
func ownedByCaller(fs.FileInfo) bool { return true }
