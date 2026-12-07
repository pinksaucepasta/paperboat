//go:build windows

package main

// macRootRunsAsSudoUser has nothing to do on Windows.
func macRootRunsAsSudoUser(string, int) error { return nil }
