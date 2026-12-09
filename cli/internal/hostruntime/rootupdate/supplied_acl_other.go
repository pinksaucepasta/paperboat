//go:build !darwin && !windows

package rootupdate

// hasExtendedACL: only macOS access lists are checked (Linux POSIX ACLs need a group-writable mode bit to grant
// write through the mask, which openSupplied already refuses).
func hasExtendedACL(string) bool { return false }
