//go:build !windows && !darwin

package ownerpath

// RootOnlyGroup reports false: no group-writable system directory is accepted outside macOS (Linux /run and /var/lib are 0755).
func RootOnlyGroup(uint32) bool { return false }
