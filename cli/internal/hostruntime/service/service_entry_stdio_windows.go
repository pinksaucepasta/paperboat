//go:build windows

package service

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// serviceLogLimit bounds a service log: a larger one starts over when the service starts.
const serviceLogLimit = 1 << 20

// serviceLogSecurity is SYSTEM and Administrators only, like the startup-error logs beside it.
const serviceLogSecurity = "D:P(A;;FA;;;SY)(A;;FA;;;BA)"

// openServiceLog opens (creating it protected) the append-only, inheritable handle a workload writes its output to.
func openServiceLog(path string) (windows.Handle, error) {
	if info, err := os.Stat(path); err == nil && info.Size() > serviceLogLimit {
		if err := os.Truncate(path, 0); err != nil {
			return 0, err
		}
	}
	descriptor, err := windows.SecurityDescriptorFromString(serviceLogSecurity)
	if err != nil {
		return 0, err
	}
	security := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor, InheritHandle: 1}
	return windows.CreateFile(windows.StringToUTF16Ptr(path), windows.FILE_APPEND_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, &security, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
}
