//go:build darwin || windows

package main

// Only Linux has the foreground container mode.
func doctorGuardNotExpected() bool { return false }
