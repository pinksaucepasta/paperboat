//go:build !windows

package main

// Unix update and uninstall use the activation lock instead (updated activation_unix.go).
func platformUpdateActivating() (bool, error) { return false, nil }
