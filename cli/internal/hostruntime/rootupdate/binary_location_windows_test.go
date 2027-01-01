//go:build windows

package rootupdate

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The staged download sits beside pb.exe, and install refuses that folder unless only SYSTEM and
// Administrators can write it, so nobody can swap the staged bytes after verification. Needs
// elevation.
func TestWindowsBinaryLocationRefusesAFolderOthersCanWrite(t *testing.T) {
	open := filepath.Join(binDir(t, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;BU)"), "pb.exe")
	writeFile(t, open, "x")
	if err := checkBinaryLocation(open); err == nil || !strings.Contains(err.Error(), "writable by") {
		t.Fatalf("a pb.exe in a folder Users can write was accepted: %v", err)
	}
	protected := filepath.Join(binDir(t, statedir.WindowsBinaryDACL), "pb.exe")
	writeFile(t, protected, "x")
	if err := checkBinaryLocation(protected); err != nil {
		t.Fatalf("the installer's own pb.exe folder was refused: %v", err)
	}
}
