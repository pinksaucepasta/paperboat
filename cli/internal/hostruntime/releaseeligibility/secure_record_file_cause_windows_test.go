//go:build windows

package releaseeligibility

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// A missing release record must still be ErrNotExist and ERROR_FILE_NOT_FOUND underneath, and the
// error text must name no path.
func TestSecureRecordFilePreservesMissingFileCause(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-release.exe")
	err := secureRecordFile(missing)
	if !errors.Is(err, os.ErrNotExist) || !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Fatalf("missing release cause was not preserved: %v", err)
	}
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("missing release cause lost the unsafe-path classification: %v", err)
	}
	if got, want := err.Error(), "release eligibility record could not be inspected"; got != want {
		t.Fatalf("filesystem diagnostic=%q, want static prose %q", got, want)
	}
}
