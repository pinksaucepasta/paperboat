//go:build windows

package releaseeligibility

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// Restored from main 15fc66e584 TestSecureWindowsReleaseFilePreservesMissingFileCause
// (updated/native_service_cleanup_windows_test.go). Main's secureWindowsReleaseFile wrapped a missing file as a
// static "Windows activation filesystem operation failed" while preserving the typed cause. The tip's file-securing
// guard for updater state is secureRecordFile (store_security_windows.go:89), built on safeStoreFailure: a static
// package-owned message with the typed causes retained for callers. A missing release record must therefore still
// be ErrNotExist and ERROR_FILE_NOT_FOUND underneath, and its text must name no path.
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
