//go:build windows

package windowsbuild

import "golang.org/x/sys/windows"

// RefuseUnsupportedWindows is the first step of every way onto a Windows machine (pb install, pb setup, pb pair,
// pb login, pb reset, the bootstrap, InstallService itself) and of updates. RtlGetNtVersionNumbers ignores both
// manifest semantics and the compatibility layer, as Tailscale's hostinfo_windows.go reads the build.
func RefuseUnsupportedWindows() error {
	_, _, build := windows.RtlGetNtVersionNumbers()
	return refuseWindowsBuild(build)
}
