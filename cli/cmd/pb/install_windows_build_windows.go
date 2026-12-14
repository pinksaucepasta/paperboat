//go:build windows

package main

import "golang.org/x/sys/windows"

// refuseOldWindows reads the real build: RtlGetVersion is not subject to the compatibility shims GetVersionEx is.
func refuseOldWindows() error { return refuseWindowsBuild(windows.RtlGetVersion().BuildNumber) }
