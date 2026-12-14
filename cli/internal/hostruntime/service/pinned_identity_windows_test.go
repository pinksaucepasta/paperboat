//go:build windows

package service

import (
	"path/filepath"
	"testing"
)

// These checks touch only test-owned files and never connect to SCM.
func TestWindowsServiceExecutableOwnershipAcceptsOnlyImmutableNativePins(t *testing.T) {
	layout, err := DefaultLayout("windows")
	if err != nil {
		t.Fatal(err)
	}
	pin := filepath.Join(layout.ReleasesRoot, "versions", "2026.10.08.20", "pb.exe")
	for _, path := range []string{layout.Binary, pin} {
		if !windowsServiceExecutableOwned(layout, path) {
			t.Fatalf("owned executable rejected: %q", path)
		}
	}
	for _, path := range []string{
		filepath.Join(layout.ReleasesRoot, "versions", "pb.exe"),
		filepath.Join(layout.ReleasesRoot, "versions", "2026.10.08.20", "other.exe"),
		filepath.Join(layout.ReleasesRoot, "versions", "2026.10.08.20", "nested", "pb.exe"),
		filepath.Join(filepath.Dir(layout.ReleasesRoot), "foreign", "2026.10.08.20", "pb.exe"),
	} {
		if windowsServiceExecutableOwned(layout, path) {
			t.Fatalf("foreign executable accepted: %q", path)
		}
	}
}
