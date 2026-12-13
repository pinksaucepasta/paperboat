//go:build windows

package configsync

import (
	"io/fs"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// platformHasExecBits is false where files carry no POSIX executable bit (Windows): the executable intent then comes from the repository.
const platformHasExecBits = false

const writeAccess = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
	windows.GENERIC_WRITE | windows.GENERIC_ALL

// unsafeSnapshotReason is the skip reason for a file the worker must not sync, or "" when it is safe to read. Same rule as Win32-OpenSSH for
// authorized_keys: the owner is the user, Administrators or SYSTEM (an elevated editor creates Administrators-owned files), and nobody else
// can write the file. Another ordinary user's file is reported as owned_by_other_user with the owner in detail, never dropped silently.
func unsafeSnapshotReason(path string, _ fs.FileInfo) (reason, detail string) {
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return "unsafe_permissions", ""
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || descriptor == nil || !descriptor.IsValid() {
		return "unsafe_permissions", ""
	}
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil {
		return "unsafe_permissions", ""
	}
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return "unsafe_permissions", ""
	}
	if !trustedSnapshotSID(owner, user.User.Sid) {
		return "owned_by_other_user", snapshotOwnerName(owner)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return "unsafe_permissions", ""
	}
	if dacl == nil { // a NULL DACL grants everyone full control
		return "writable_by_other_users", ""
	}
	return snapshotDACLReason(dacl, user.User.Sid), ""
}

// Allow-type ACEs other than ACCESS_ALLOWED_ACE_TYPE (winnt.h; x/sys/windows does not name them).
const (
	accessAllowedObjectACE         = 5
	accessAllowedCallbackACE       = 9
	accessAllowedCallbackObjectACE = 11
)

// snapshotDACLReason is unsafeSnapshotReason's access-list half: "" when no allow entry gives write to anyone but
// the user, Administrators, SYSTEM or CREATOR OWNER. An object or callback allow entry that grants write is refused,
// since its SID is not read here.
func snapshotDACLReason(dacl *windows.ACL, user *windows.SID) string {
	for index := uint32(0); index < uint32(dacl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, index, &ace) != nil || ace == nil {
			return "unsafe_permissions"
		}
		if ace.Mask&writeAccess == 0 {
			continue
		}
		// Mask sits at the same offset in every allow type; only the basic one has its SID at SidStart.
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			if sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)); !trustedSnapshotSID(sid, user) && !sid.IsWellKnown(windows.WinCreatorOwnerSid) {
				return "writable_by_other_users"
			}
		case accessAllowedObjectACE, accessAllowedCallbackACE, accessAllowedCallbackObjectACE:
			return "writable_by_other_users"
		}
	}
	return ""
}

// snapshotOwnerName is DOMAIN\\name for an owner SID, or the SID string when it does not resolve.
func snapshotOwnerName(sid *windows.SID) string {
	if account, domain, _, err := sid.LookupAccount(""); err == nil {
		if domain == "" {
			return account
		}
		return domain + `\` + account
	}
	return sid.String()
}

func trustedSnapshotSID(sid, user *windows.SID) bool {
	return sid.Equals(user) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.IsWellKnown(windows.WinLocalSystemSid)
}

// Windows has no POSIX executable bits. Managed regular files use a stable
// private-file policy in snapshots so Windows and Unix peers do not oscillate
// solely because os.FileMode reports synthetic 0666 bits on Windows.
func snapshotFileMode(fs.FileInfo) os.FileMode { return 0o600 }
