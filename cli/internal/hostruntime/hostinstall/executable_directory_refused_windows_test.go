//go:build windows

package hostinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// A folder in place of Program Files\Paperboat (or a state folder) that another account owns keeps WRITE_DAC whatever
// access list the installer sets, so it is refused and left exactly as it was; the same folder owned by
// Administrators gets the installer's access list; a junction in its place is refused and its target left alone.
func TestExecutableDirectoryOwnedByAnotherAccountIsRefusedUnchanged(t *testing.T) {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if !token.IsElevated() || user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		t.Skip("elevated administrator (not SYSTEM) required")
	}
	path := filepath.Join(t.TempDir(), "Paperboat")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	const planted = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;BU)"
	descriptor, err := windows.SecurityDescriptorFromString(planted)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, user.User.Sid, nil, dacl, nil)
	}); err != nil {
		t.Fatal(err)
	}
	// This account runs the installer elevated, but it could have made the folder unelevated: not a trusted owner.
	if err := ensureWindowsDirectoryDACL(path, statedir.WindowsBinaryDACL); err == nil {
		t.Fatal("a folder another account owns was accepted")
	}
	if !windowssecurity.OwnerMatchesSID(path, user.User.Sid) || !windowssecurity.ProtectedDACLMatches(path, planted) {
		t.Fatal("the refused folder was changed")
	}

	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, administrators, nil, nil, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsDirectoryDACL(path, statedir.WindowsBinaryDACL); err != nil {
		t.Fatal(err)
	}
	if !windowssecurity.OwnerMatchesSID(path, administrators) || !windowssecurity.ProtectedDACLMatches(path, statedir.WindowsBinaryDACL) {
		t.Fatal("the Administrators-owned folder was not given the installer's access list")
	}

	target := t.TempDir()
	before, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(t.TempDir(), "Paperboat")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", junction, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, output)
	}
	// The refusal must be openWindowsDirectoryNoFollow's, not a later step's: without that reparse check the
	// junction is refused only because setting a DACL on a reparse handle fails, which this assertion would miss.
	junctionErr := ensureWindowsDirectoryDACL(junction, statedir.WindowsBinaryDACL)
	if junctionErr == nil {
		t.Fatal("a junction in place of the folder was accepted")
	}
	if want := junction + " is not a plain directory"; !strings.Contains(junctionErr.Error(), want) {
		t.Fatalf("a junction was refused for the wrong reason: %v; want the openWindowsDirectoryNoFollow refusal %q", junctionErr, want)
	}
	after, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if before.String() != after.String() {
		t.Fatalf("the junction's target changed: %s -> %s", before, after)
	}
}
