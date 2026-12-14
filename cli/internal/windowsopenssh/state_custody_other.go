//go:build !windows

package windowsopenssh

func prepareStateDirectories(string, string) error { return ErrInstallerUnavailable }
