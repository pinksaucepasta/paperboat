//go:build !unix

package main

// startProfileDumps does nothing here: Windows has no SIGUSR1 (the CPU hook in cpu_profile.go still works).
func startProfileDumps() func() { return nil }
