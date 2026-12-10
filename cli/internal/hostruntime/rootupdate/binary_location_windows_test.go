//go:build windows

package rootupdate

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Replaces main 15fc66e584 TestWindowsStagedRuntimeSwappedBeforePublishIsRefused. The tip has no publish step that
// re-verifies a staged file, because the staged download sits in the same folder as pb.exe and install refuses that
// folder (and pb.exe) unless only SYSTEM and Administrators can write it (rootupdate.go install CheckBinary), so
// nobody else can swap the staged bytes between verification and the swap. This pins that refusal. Elevated only
// (cli/tools/win-test-exec/elevated_tests.txt): binDir makes folders owned by Administrators.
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
