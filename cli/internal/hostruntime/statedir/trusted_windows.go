//go:build windows

package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

// openTrusted opens path without following a reparse point (FILE_FLAG_OPEN_REPARSE_POINT; a link in its place is
// refused) and checks the opened handle: a regular file, owned by SYSTEM or Administrators and writable by nobody
// else (adminOnly). Its directory must pass CheckAdminOnly too, as the Unix side checks the parent.
func openTrusted(path string) (*os.File, error) {
	path = filepath.Clean(path)
	name, err := windows.UTF16PtrFromString(windowssecurity.LongPath(path))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := checkTrustedHandle(handle, path); err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	if err := CheckAdminOnly(filepath.Dir(path)); err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func checkTrustedHandle(handle windows.Handle, path string) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return fmt.Errorf("%s is not a regular file", path)
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%s: the security descriptor could not be read: %w", path, err)
	}
	return adminOnly(descriptor, path)
}

// CheckAdminOnly requires path (a file or directory) to be no reparse point, owned by SYSTEM, Administrators or
// TrustedInstaller, and writable by nobody else: the Windows half of the Unix "root-owned, not writable by others"
// rule. paperboatd's packages (rootupdate) use it for what they trust outside root\.
func CheckAdminOnly(path string) error {
	name, err := windows.UTF16PtrFromString(windowssecurity.LongPath(path))
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a link", path)
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%s: the security descriptor could not be read: %w", path, err)
	}
	return adminOnly(descriptor, path)
}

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

// adminOnly: an admin owner, a DACL (a NULL DACL grants everyone everything), and no allow entry with a write right
// for any other SID (inherit-only entries apply to children, not to this object). An object or callback allow entry
// that grants write is refused, since its SID is not read here (rootupdate's checkAdminDescriptor).
func adminOnly(descriptor *windows.SECURITY_DESCRIPTOR, path string) error {
	if descriptor == nil || !descriptor.IsValid() {
		return fmt.Errorf("%s has no valid security descriptor", path)
	}
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil || !adminSID(owner) {
		return fmt.Errorf("%s is not owned by SYSTEM or Administrators", path)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return fmt.Errorf("%s: its access list could not be read: %w", path, err)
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

// WindowsBinaryDACL is the installed pb.exe's access list and its folder's: SYSTEM and Administrators full; every local
// user may read and run pb.exe (the login user's children run it). The installer sets it on the folder, the updater
// on each new pb.exe before it is moved in.
const WindowsBinaryDACL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"

// rootFileDACL is root\'s access for one file: SYSTEM and Administrators only, protected. The owner is the
// writer's default owner (SYSTEM for paperboatd, Administrators for an elevated terminal), which openTrusted accepts.
const rootFileDACL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)"

func rootFileOptions() atomicfile.Options {
	return atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: rootFileDACL}
}

// TrustedWindowsOwner is SYSTEM, BUILTIN\Administrators (an elevated administrator's default owner) or the account
// this process runs as (SYSTEM for paperboatd; tests run unelevated).
func TrustedWindowsOwner(owner *windows.SID) bool {
	if owner == nil {
		return false
	}
	if owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return true
	}
	// An elevated process (the installer) trusts only SYSTEM and Administrators: its own account could have planted
	// the object unelevated.
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	return err == nil && !token.IsElevated() && windows.EqualSid(owner, user.User.Sid)
}
