//go:build windows

package rootupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
)

// binDir makes a folder with the given access list, as Program Files\Paperboat\bin. Elevated only (in
// cli/tools/win-test-exec/elevated_tests.txt): the lists leave the unelevated account no write.
func binDir(t *testing.T, sddl string) string {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process: the bin folder is SYSTEM + Administrators only")
	}
	windowstest.OwnNewObjectsAsAdministrators(t)
	dir := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	return dir
}

// P-17 on the update path: the pb.exe an update installs, and the one a rollback puts back, admit every local user
// to read and run it and nobody but SYSTEM and Administrators to change it.
func TestWindowsUpdateAndRollbackLeavePbExeRunnableByEveryUser(t *testing.T) {
	testRoot(t)
	binary := filepath.Join(binDir(t, statedir.WindowsBinaryDACL), "pb.exe")
	writeFile(t, binary, "old")
	previousDigest, previousLength, err := savePrevious(binary)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	if err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1"); err != nil {
		t.Fatal(err)
	}
	windowstest.RequireUsersReadRunNoWrite(t, binary)
	// The rollback call ConfirmOrRollback and a failed swap make.
	if err := installBinary(context.Background(), PreviousBinary(), binary, previousLength, previousDigest, "2026.12.10.1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(binary); string(got) != "old" {
		t.Fatalf("rolled back pb.exe = %q", got)
	}
	windowstest.RequireUsersReadRunNoWrite(t, binary)
}

// A bin folder whose access list lost the Users entry still yields a pb.exe every user can run: the swap sets the
// list on the file instead of inheriting the folder's.
func TestWindowsSwapSetsTheUsersEntryTheFolderLacks(t *testing.T) {
	binary := filepath.Join(binDir(t, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"), "pb.exe")
	writeFile(t, binary, "old")
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	if err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1"); err != nil {
		t.Fatal(err)
	}
	windowstest.RequireUsersReadRunNoWrite(t, binary)
}
