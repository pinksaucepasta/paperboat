// Package windowsbuild refuses Windows versions older than the oldest one pb supports.
package windowsbuild

import "fmt"

// MinimumWindowsBuild is Windows Server 2022, the oldest supported Windows: it admits Windows 11 (22000 and newer)
// and Server 2025 and refuses Windows 10 (last build 19045) and Server 2019. It covers ConPTY (17763) and the
// install lock's \\.\pipe\ProtectedPrefix\ namespace (16299).
const MinimumWindowsBuild = 20348

// UnsupportedWindowsError refuses an install on a Windows build older than MinimumWindowsBuild; nothing was changed.
type UnsupportedWindowsError struct{ Build uint32 }

func (e *UnsupportedWindowsError) Error() string {
	return fmt.Sprintf("Paperboat needs Windows 11, or Windows Server 2022 or newer. This computer runs build %d.", e.Build)
}

func refuseWindowsBuild(build uint32) error {
	if build >= MinimumWindowsBuild {
		return nil
	}
	return &UnsupportedWindowsError{Build: build}
}
