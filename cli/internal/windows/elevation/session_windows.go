//go:build windows

package elevation

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var procWTSQuerySessionInformationW = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

// WTS_INFO_CLASS values (wtsapi32.h).
const (
	wtsUserName   = 5
	wtsDomainName = 7
)

// SessionUser is the account signed in to this process's Windows session (DOMAIN\name): the person at the screen,
// also when an administrator typed their own credentials into the UAC prompt over that person's shoulder, or ran an
// elevated terminal as themselves on that desktop. It is "" when the session has no user: session 0, where services
// and Windows OpenSSH logons run.
func SessionUser() (string, error) {
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return "", err
	}
	name, err := sessionString(session, wtsUserName)
	if err != nil || name == "" {
		return "", err
	}
	domain, err := sessionString(session, wtsDomainName)
	if err != nil || domain == "" {
		return name, err
	}
	return domain + `\` + name, nil
}

func sessionString(session uint32, class uintptr) (string, error) {
	var buffer *uint16
	var size uint32
	ok, _, callErr := procWTSQuerySessionInformationW.Call(0, uintptr(session), class,
		uintptr(unsafe.Pointer(&buffer)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return "", callErr
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buffer)))
	return windows.UTF16PtrToString(buffer), nil
}
