//go:build windows

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// P-17: a second standard user must be able to start the installed pb so pb
// itself can say who set this computer up; Windows answered "Access is denied"
// because the command directory and pb.exe admitted only the enrolled user.
// Every local user may read and run them; only SYSTEM and Administrators may
// change them.
func TestCommandSlotIsUsersReadExecute(t *testing.T) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	if !token.IsElevated() {
		t.Skip("elevated Windows runner required")
	}
	ownerSID := "S-1-5-21-101-202-303-1001"
	system, err := windowsRuntimeTrustedOwner()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		return windows.SetNamedSecurityInfo(bin, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, administrators, nil, nil, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsExecutableDirectory(bin, ""); err != nil {
		t.Fatal(err)
	}
	if !windowssecurity.ProtectedDACLMatches(bin, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)") {
		t.Fatal("command directory does not admit local users read/execute")
	}
	path := filepath.Join(bin, "pb.exe")
	if err := os.WriteFile(path, []byte("pb"), 0o600); err != nil {
		t.Fatal(err)
	}
	pin := filepath.Join(root, "pin.exe")
	if err := os.WriteFile(pin, []byte("pb"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := windowsCommandSlot
	windowsCommandSlot = func(candidate string) bool { return filepath.Clean(candidate) == filepath.Clean(path) }
	t.Cleanup(func() { windowsCommandSlot = previous })
	if err := applyWindowsExecutableACL(path, ownerSID); err != nil {
		t.Fatal(err)
	}
	if !windowsRuntimeSecurityMatches(path, system, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)") {
		t.Fatal("pb.exe does not admit local users read/execute")
	}
	// A pin keeps the enrolled-user policy session-owner and pin custody check exactly.
	if err := applyWindowsExecutableACL(pin, ownerSID); err != nil {
		t.Fatal(err)
	}
	if !windowsRuntimeSecurityMatches(pin, system, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;"+ownerSID+")") {
		t.Fatal("a pin was opened to local users")
	}
	for name, tc := range map[string]struct {
		dacl string
		ok   bool
	}{
		"users read/execute":               {windowsStableExecutableDACL, true},
		"enrolled read/execute (pre-P-17)": {windowsEnrolledExecutableDACL(ownerSID), true},
		"users write":                      {"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;BU)", false},
		"enrolled write":                   {"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + ownerSID + ")", false},
		"extra everyone read":              {"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)(A;;FR;;;WD)", false},
		"other user read/execute":          {"D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;S-1-5-21-101-202-303-1002)", false},
	} {
		if err := applyWindowsOwnedDACL(path, system, tc.dacl); err != nil {
			t.Fatal(name, err)
		}
		err := validateWindowsRuntimeExecutableSecurity(path, system, ownerSID, "test")
		if tc.ok != (err == nil) {
			t.Fatalf("%s: accepted=%t, want %t (%v)", name, err == nil, tc.ok, err)
		}
	}
}
