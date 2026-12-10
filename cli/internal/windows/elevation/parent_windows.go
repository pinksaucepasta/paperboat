//go:build windows

package elevation

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// IsParentProcessElevated reports whether the process that started this one has a full administrator token: an
// elevated terminal, an administrator's SSH session, CI. A UAC re-run, and runas started by a standard process, have
// that medium-integrity caller as their parent (AppInfo sets it), so they answer false; so does a parent that exited,
// whose id may already belong to a newer process.
func IsParentProcessElevated() bool {
	var info windows.PROCESS_BASIC_INFORMATION
	if windows.NtQueryInformationProcess(windows.CurrentProcess(), windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil) != nil {
		return false
	}
	parent, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(info.InheritedFromUniqueProcessId))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(parent)
	parentStart, ok := processStart(parent)
	ownStart, ownOK := processStart(windows.CurrentProcess())
	if !ok || !ownOK || parentStart >= ownStart {
		return false // a reused id: the process with it now started after this one
	}
	var token windows.Token
	if windows.OpenProcessToken(parent, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

func processStart(process windows.Handle) (int64, bool) {
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(process, &created, &exited, &kernel, &user) != nil {
		return 0, false
	}
	return created.Nanoseconds(), true
}
