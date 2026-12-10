package windowstest

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// RequireUsersReadRunNoWrite fails t unless BUILTIN\Users may read and run path and no allow entry gives anyone but
// SYSTEM or Administrators a write right (P-17: a second, standard account must be able to start pb.exe).
func RequireUsersReadRunNoWrite(t testing.TB, path string) {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("reading %s's access list: %v", path, err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("%s has no access list: %v", path, err)
	}
	const (
		readRun = windows.FILE_READ_DATA | windows.FILE_EXECUTE | windows.FILE_READ_ATTRIBUTES | windows.FILE_READ_EA | windows.SYNCHRONIZE
		write   = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES |
			windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL
	)
	var users uint32
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.IsWellKnown(windows.WinBuiltinUsersSid) {
			users |= uint32(ace.Mask)
		}
		admin := sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid)
		if !admin && uint32(ace.Mask)&write != 0 {
			t.Fatalf("%s gives %s write rights %#x", path, sid, uint32(ace.Mask)&write)
		}
	}
	if users&readRun != readRun {
		t.Fatalf("Users' rights on %s = %#x, want read and run", path, users)
	}
}
