//go:build windows

package windowsopenssh

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// W2-7: PaperboatSshd's service.log lost its per-start protection with the generation services; an existing log with
// a widened access list kept it across restarts. Every start gives it SYSTEM as owner and the owner-read DACL again.
func TestServiceLogIsProtectedAtEveryStart(t *testing.T) {
	owner := platformOwnerSID()
	path := filepath.Join(t.TempDir(), "service.log")
	if err := os.WriteFile(path, []byte("earlier output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setFileSecurity(path, "O:BAD:P(A;;FA;;;WD)"); err != nil {
		t.Fatal(err)
	}
	file, err := openServiceLog(path, owner)
	if err != nil || file == nil {
		t.Fatalf("opening the log: %v", err)
	}
	file.Close()
	if !windowssecurity.ProtectedDACLMatches(path, configFileDACL(owner)) {
		t.Fatal("service.log kept its widened access list")
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	if !windowssecurity.OwnerMatchesSID(path, system) {
		t.Fatal("service.log is not SYSTEM's")
	}
}
