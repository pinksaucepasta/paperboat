//go:build windows

package elevation

import (
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stillActive is the exit code GetExitCodeProcess gives a process that has not exited (STILL_ACTIVE).
const stillActive = 259

// IsParentProcessElevated reports whether the process that started this one has a full administrator token: an
// elevated terminal, an administrator's SSH session, CI. A UAC re-run, and runas started by a standard process, have
// that medium-integrity caller as their parent (AppInfo sets it), so they answer false; so does a parent that exited,
// whose id may already belong to a newer process.
func IsParentProcessElevated() bool {
	parent, ok := openParent(0)
	if !ok {
		return false
	}
	defer windows.CloseHandle(parent)
	// An exited process stays openable, with a readable token, while any handle to it is open (an antivirus scan, a
	// tracer: briefly, at random), so a parent that exited is not always refused by openParent (#157).
	// shortcut: a parent that exited with code 259 (STILL_ACTIVE) reads as active here; needs a lingering handle and an elevated parent, so rare; upgrade by also waiting on the process handle.
	var exitCode uint32
	if windows.GetExitCodeProcess(parent, &exitCode) != nil || exitCode != stillActive {
		return false
	}
	return processElevated(parent)
}

// WatchElevatingParent calls cancel when the unelevated pb that re-ran this one through UAC (RerunElevated) ends:
// its Ctrl-C, its bound or its crash must not leave this elevated pb running unattended. That medium-integrity
// caller cannot end or job this high-integrity process (AppInfo hands it a limited handle), so this side watches, as
// tailscaled's subprocess watches its parent (cmd/tailscaled/tailscaled_windows.go, stdin EOF). Only an unelevated
// parent running this same executable is watched: an elevated terminal, a service or Explorer never is.
func WatchElevatingParent(cancel func()) {
	if !IsCurrentProcessElevated() {
		return
	}
	parent, ok := openParent(windows.SYNCHRONIZE)
	if !ok {
		return
	}
	if processElevated(parent) || !sameImage(parent) {
		_ = windows.CloseHandle(parent)
		return
	}
	go watchParent(parent, cancel)
}

// watchParent waits for parent to end, then calls cancel; it closes parent.
func watchParent(parent windows.Handle, cancel func()) {
	defer windows.CloseHandle(parent)
	if event, err := windows.WaitForSingleObject(parent, windows.INFINITE); err == nil && event == windows.WAIT_OBJECT_0 {
		cancel()
	}
}

// openParent opens the process that started this one with access (plus query rights), unless it exited and its id
// may already belong to a newer process.
func openParent(access uint32) (windows.Handle, bool) {
	var info windows.PROCESS_BASIC_INFORMATION
	if windows.NtQueryInformationProcess(windows.CurrentProcess(), windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil) != nil {
		return 0, false
	}
	parent, err := windows.OpenProcess(access|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(info.InheritedFromUniqueProcessId))
	if err != nil {
		return 0, false
	}
	parentStart, ok := processStart(parent)
	ownStart, ownOK := processStart(windows.CurrentProcess())
	if !ok || !ownOK || parentStart >= ownStart {
		_ = windows.CloseHandle(parent)
		return 0, false // a reused id: the process with it now started after this one
	}
	return parent, true
}

func processElevated(process windows.Handle) bool {
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

// sameImage reports whether process runs this process's own executable.
func sameImage(process windows.Handle) bool {
	own, err := os.Executable()
	if err != nil {
		return false
	}
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if windows.QueryFullProcessImageName(process, 0, &buffer[0], &size) != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(windows.UTF16ToString(buffer[:size])), filepath.Clean(own))
}

func processStart(process windows.Handle) (int64, bool) {
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(process, &created, &exited, &kernel, &user) != nil {
		return 0, false
	}
	return created.Nanoseconds(), true
}
