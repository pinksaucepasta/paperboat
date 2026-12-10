//go:build windows

package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// Restored from main 15fc66e584 TestNativeWindowsPinnedBinaryPolicies (updated/pinned_binary_native_windows_test.go).
// Main pinned a staged binary against an owner SID, a set of DACL policies and a digest/length. The tip has no
// pinned-binary verifier: pb.exe's policy is the composition the updater actually runs — checkBinaryLocation
// (replace_windows.go:116, via checkAdminOnly) refuses a pb.exe or its folder that a non-SYSTEM/Administrators
// account owns or can write, copyVerified (replace.go:71) refuses bytes whose length or digest are not the recorded
// ones, and swapIn (replace_windows.go:43) sets exactly statedir.WindowsBinaryDACL on the staged file before moving
// it in. Elevated only (cli/tools/win-test-exec/elevated_tests.txt): binDir's folders are Administrators-owned.
func TestNativeWindowsPinnedBinaryPolicies(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	otherSID := user.User.Sid.String() // any non-SYSTEM/Administrators account: the "enrolled" writer in main's table

	install := func(t *testing.T, binary, want string) {
		t.Helper()
		source := filepath.Join(t.TempDir(), "new.exe")
		writeFile(t, source, "new binary")
		if err := installBinary(context.Background(), source, binary, int64(len("new binary")), digestOf("new binary"), "2026.12.9.1"); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(binary); string(got) != want {
			t.Fatalf("pb.exe = %q, want %q", got, want)
		}
		if !windowssecurity.ProtectedDACLMatches(binary, statedir.WindowsBinaryDACL) {
			t.Fatalf("installed pb.exe does not carry exactly the protected WindowsBinaryDACL (%s)", statedir.WindowsBinaryDACL)
		}
		windowstest.RequireUsersReadRunNoWrite(t, binary)
	}

	t.Run("valid_policy_and_folder_are_accepted_and_installed_exactly", func(t *testing.T) {
		binary := filepath.Join(binDir(t, statedir.WindowsBinaryDACL), "pb.exe")
		writeFile(t, binary, "old")
		if err := checkBinaryLocation(binary); err != nil {
			t.Fatalf("the installer's own pb.exe and folder were refused: %v", err)
		}
		install(t, binary, "new binary")
	})

	t.Run("users_write_on_the_folder_is_refused", func(t *testing.T) {
		binary := filepath.Join(binDir(t, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;BU)"), "pb.exe")
		writeFile(t, binary, "old")
		if err := checkBinaryLocation(binary); err == nil || !strings.Contains(err.Error(), "writable by") {
			t.Fatalf("a pb.exe in a folder Users can write was accepted: %v", err)
		}
	})

	t.Run("a_nonadmin_write_entry_on_the_file_is_refused", func(t *testing.T) {
		binary := filepath.Join(binDir(t, statedir.WindowsBinaryDACL), "pb.exe")
		writeFile(t, binary, "old")
		// An unprotected DACL that gives one ordinary account full control of pb.exe itself.
		descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + otherSID + ")")
		if err != nil {
			t.Fatal(err)
		}
		dacl, _, err := descriptor.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetNamedSecurityInfo(binary, windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			t.Fatal(err)
		}
		if err := checkBinaryLocation(binary); err == nil || !strings.Contains(err.Error(), "writable by "+otherSID) {
			t.Fatalf("a pb.exe one ordinary account can write was accepted: %v", err)
		}
	})

	t.Run("wrong_owner_is_refused", func(t *testing.T) {
		binary := filepath.Join(binDir(t, statedir.WindowsBinaryDACL), "pb.exe")
		writeFile(t, binary, "old")
		if err := windowssecurity.WithRestorePrivilege(func() error {
			return windows.SetNamedSecurityInfo(binary, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, user.User.Sid, nil, nil, nil)
		}); err != nil {
			t.Fatal(err)
		}
		if err := checkBinaryLocation(binary); err == nil || !strings.Contains(err.Error(), "not owned by SYSTEM or Administrators") {
			t.Fatalf("a pb.exe owned by an ordinary account was accepted: %v", err)
		}
	})

	// Main refused a pin carrying an unexpected read ACE. On the tip that ACE can arrive by inheritance from the
	// folder (or sit unprotected on the source): swapIn replaces the staged file's list wholesale, so what lands
	// as pb.exe is exactly WindowsBinaryDACL whatever it carried before.
	t.Run("unexpected_read_ace_and_unprotected_source_do_not_reach_the_installed_binary", func(t *testing.T) {
		binary := filepath.Join(binDir(t, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)(A;OICI;FR;;;WD)"), "pb.exe")
		writeFile(t, binary, "old")
		source := filepath.Join(t.TempDir(), "new.exe")
		writeFile(t, source, "new binary")
		descriptor, err := windows.SecurityDescriptorFromString("D:(A;;FA;;;WD)")
		if err != nil {
			t.Fatal(err)
		}
		dacl, _, err := descriptor.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetNamedSecurityInfo(source, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			t.Fatal(err)
		}
		if err := installBinary(context.Background(), source, binary, int64(len("new binary")), digestOf("new binary"), "2026.12.9.1"); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(binary); string(got) != "new binary" {
			t.Fatalf("pb.exe = %q", got)
		}
		if !windowssecurity.ProtectedDACLMatches(binary, statedir.WindowsBinaryDACL) {
			t.Fatal("the installed pb.exe kept an inherited or unprotected access list instead of exactly WindowsBinaryDACL")
		}
		windowstest.RequireUsersReadRunNoWrite(t, binary)
	})

	t.Run("wrong_digest_is_refused_and_changes_nothing", func(t *testing.T) {
		dir := binDir(t, statedir.WindowsBinaryDACL)
		binary := filepath.Join(dir, "pb.exe")
		writeFile(t, binary, "old")
		source := filepath.Join(t.TempDir(), "new.exe")
		writeFile(t, source, "new binary")
		err := installBinary(context.Background(), source, binary, int64(len("new binary")), digestOf("other"), "2026.12.9.1")
		if !errors.Is(err, ErrInvalidRelease) {
			t.Fatalf("installBinary with a wrong digest = %v, want ErrInvalidRelease", err)
		}
		if got, _ := os.ReadFile(binary); string(got) != "old" {
			t.Fatalf("pb.exe = %q after a refused install", got)
		}
		if matches, _ := filepath.Glob(filepath.Join(dir, "pb.old-*.exe")); len(matches) != 0 {
			t.Fatalf("the old binary was moved aside before verification: %v", matches)
		}
	})

	t.Run("wrong_length_is_refused_and_changes_nothing", func(t *testing.T) {
		dir := binDir(t, statedir.WindowsBinaryDACL)
		binary := filepath.Join(dir, "pb.exe")
		writeFile(t, binary, "old")
		source := filepath.Join(t.TempDir(), "new.exe")
		writeFile(t, source, "new binary")
		err := installBinary(context.Background(), source, binary, int64(len("new binary"))+1, digestOf("new binary"), "2026.12.9.1")
		if !errors.Is(err, ErrInvalidRelease) {
			t.Fatalf("installBinary with a wrong length = %v, want ErrInvalidRelease", err)
		}
		if got, _ := os.ReadFile(binary); string(got) != "old" {
			t.Fatalf("pb.exe = %q after a refused install", got)
		}
	})
}
