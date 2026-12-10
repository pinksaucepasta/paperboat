//go:build windows

package statedir

import "golang.org/x/sys/windows"

// Privileged reports an elevated process (an administrator terminal, or a service as LocalSystem).
func Privileged() bool { return windows.GetCurrentProcessToken().IsElevated() }
