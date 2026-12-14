//go:build windows

package hostinstall

import "golang.org/x/sys/windows"

// RefuseUnsupportedWindows is the first step of every way onto a Windows machine (pb install, pb setup, pb pair,
// pb login's fresh start, InstallService itself). RtlGetVersion is not subject to GetVersionEx's compatibility shims.
func RefuseUnsupportedWindows() error { return refuseWindowsBuild(windows.RtlGetVersion().BuildNumber) }
