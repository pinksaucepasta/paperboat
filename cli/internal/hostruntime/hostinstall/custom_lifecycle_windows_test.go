//go:build windows

package hostinstall

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// customInstalledFixture seeds an installed pb.exe and its protected install record (statedir install.json) in
// temporary locations and points the installer at them: the installed-binary seam for pb.exe, SetBaseForTest for
// the record. The folders are created through ensureWindowsDirectoryDACL, so they are Administrators-owned like a
// real install's.
func customInstalledFixture(t *testing.T) (binary, record string, binaryBody, recordBody []byte) {
	t.Helper()
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	base := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(base, "state"), filepath.Join(base, "run")))
	if err := ensureWindowsDirectoryDACL(statedir.Base(), windowsBaseDACL(testSID)); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsDirectoryDACL(statedir.RootDir(), windowsRootDACL()); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "Paperboat")
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{root, bin} {
		if err := ensureWindowsDirectoryDACL(dir, statedir.WindowsBinaryDACL); err != nil {
			t.Fatal(err)
		}
	}
	binary = filepath.Join(bin, "pb.exe")
	binaryBody = []byte("installed pb.exe bytes")
	if err := os.WriteFile(binary, binaryBody, 0o600); err != nil {
		t.Fatal(err)
	}
	previousPath := installedBinaryPath
	installedBinaryPath = func() string { return binary }
	t.Cleanup(func() { installedBinaryPath = previousPath })
	record = statedir.InstallFile()
	recordBody = []byte("protected install declaration")
	if err := os.WriteFile(record, recordBody, 0o600); err != nil {
		t.Fatal(err)
	}
	return binary, record, binaryBody, recordBody
}

// InstallService installs only the pinned running image, and only when its digest matches the caller's
// verified source. A mismatch changes neither the installed bytes nor the install record.
func TestTask39CustomNativeInstalledLifecycle(t *testing.T) {
	binary, record, binaryBody, recordBody := customInstalledFixture(t)

	request := InstallRequest{User: "ana", UserSID: testSID, Home: `C:\Users\ana`,
		ControlURL: "https://control.example.test", SourceLength: 1, SourceSHA256: strings.Repeat("0", 64)}
	err := InstallService(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "changed after pb verified it") {
		t.Fatalf("a candidate whose bytes differ from the verified source: err = %v", err)
	}
	if got, readErr := os.ReadFile(binary); readErr != nil || string(got) != string(binaryBody) {
		t.Fatalf("the failed candidate changed the installed bytes: %q (%v)", got, readErr)
	}
	if got, readErr := os.ReadFile(record); readErr != nil || string(got) != string(recordBody) {
		t.Fatalf("the failed candidate changed the protected install declaration: %q (%v)", got, readErr)
	}
	if _, statErr := os.Lstat(binary + ".new"); !os.IsNotExist(statErr) {
		t.Fatalf("a staged copy of the refused candidate was left: %v", statErr)
	}
}
