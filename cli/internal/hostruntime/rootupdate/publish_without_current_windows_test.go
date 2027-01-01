//go:build windows

package rootupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Publishing the staged image when no current pb.exe exists installs it and leaves pb.previous, the
// only good rollback image, as it was. Needs elevation.
func TestWindowsPublishWithoutCurrentKeepsTheRollbackImage(t *testing.T) {
	testRoot(t)
	previousSource := filepath.Join(t.TempDir(), "pb.exe")
	writeFile(t, previousSource, "previous")
	if _, _, err := savePrevious(previousSource); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(binDir(t, statedir.WindowsBinaryDACL), "pb.exe")
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	if err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1"); err != nil {
		t.Fatalf("publishing with no current pb.exe: %v", err)
	}
	requireFileBody(t, binary, "new binary")
	requireFileBody(t, PreviousBinary(), "previous")
	if aside, _ := filepath.Glob(filepath.Join(filepath.Dir(binary), "pb.old-*.exe")); len(aside) != 0 {
		t.Fatalf("a moved-aside image was left: %v", aside)
	}
	if _, err := os.Lstat(PreviousBinary()); err != nil {
		t.Fatal(err)
	}
}
