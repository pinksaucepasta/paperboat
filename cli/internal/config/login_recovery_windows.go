//go:build windows

package config

// repairOwnDirectory is a no-op on Windows: ensureProfileDirectory resets the directory's owner-only ACL.
func repairOwnDirectory(string) error { return nil }
