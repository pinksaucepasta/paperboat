//go:build windows

package rootupdate

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// writeAccess is any right that lets a holder change a file or a directory's entries.
const writeAccess = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES |
	0x40 /* FILE_DELETE_CHILD */ | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL

// Allow-type ACEs other than ACCESS_ALLOWED_ACE_TYPE (winnt.h; x/sys/windows does not name them).
const (
	accessAllowedObjectACE         = 5
	accessAllowedCallbackACE       = 9
	accessAllowedCallbackObjectACE = 11
)

// trustedInstaller is NT SERVICE\TrustedInstaller, which owns and may write Program Files.
const trustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// checkAdminOnly requires path to be no reparse point, owned by SYSTEM, Administrators or TrustedInstaller, and
// writable by nobody else (inherit-only entries apply to children, not to path itself). This is the Windows half
// of the Unix "root-owned, not writable by others" rule (the same rule configsync applies to synced files).
func checkAdminOnly(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a link", path)
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || descriptor == nil || !descriptor.IsValid() {
		return fmt.Errorf("%s: the security descriptor could not be read: %v", path, err)
	}
	return checkAdminDescriptor(path, descriptor)
}

// checkAdminDescriptor is the owner and access-list half of checkAdminOnly, also used on an open handle.
func checkAdminDescriptor(path string, descriptor *windows.SECURITY_DESCRIPTOR) error {
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil || !adminSID(owner) {
		return fmt.Errorf("%s is not owned by SYSTEM or Administrators", path)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	if dacl == nil {
		return fmt.Errorf("%s grants everyone full control", path)
	}
	for index := uint32(0); index < uint32(dacl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, index, &ace) != nil || ace == nil {
			return fmt.Errorf("%s: its access list could not be read", path)
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Mask&writeAccess == 0 {
			continue
		}
		// Mask sits at the same offset in every allow type; only the basic one has its SID at SidStart.
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			if sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)); !adminSID(sid) {
				return fmt.Errorf("%s is writable by %s", path, sid.String())
			}
		case accessAllowedObjectACE, accessAllowedCallbackACE, accessAllowedCallbackObjectACE:
			return fmt.Errorf("%s has an access list entry of a kind this check cannot read that grants write", path)
		}
	}
	return nil
}

func adminSID(sid *windows.SID) bool {
	return sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.String() == trustedInstaller
}
