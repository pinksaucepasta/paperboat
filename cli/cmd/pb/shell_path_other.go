//go:build windows

package main

// Windows installs put pb on PATH through the installer's own PATH handling; no shell startup files are edited.
func addInstallDirToShellPath(string, string, string, int, bool) ([]string, error) { return nil, nil }
func removeShellPathBlocks(string, int) ([]string, error)                          { return nil, nil }
