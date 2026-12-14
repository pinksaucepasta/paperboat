//go:build !windows

package elevation

// WatchElevatingParent is Windows-only (a UAC re-run's child watches its caller).
func WatchElevatingParent(func()) {}
