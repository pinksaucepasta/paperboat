//go:build !windows

package windowsopenssh

// prepareStateDirectories has no folders to secure off Windows, like setManagedKeysSecurity.
func prepareStateDirectories(string, string) error { return nil }
