//go:build linux || darwin

package hostinstall

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 (install_unix_test.go:35
// TestUninstallPendingInstallationDoesNotRequireEnrollment). Main's pending installation (EnrollmentPending)
// uninstalled without enrolled service configuration and removed its files. The one-service install record
// (statedir.Install) carries no enrollment; a pending installation is one whose record was never written
// (statedir.ErrNotInstalled), and uninstall proceeds without it, skipping only the login user's own steps
// (paperboatd_uninstall_unix.go:58-68, 76, 89). Guard: paperboatd_uninstall_unix.go:61 (the ErrNotInstalled
// exemption from the fail-closed unreadable-record refusal).
func TestUninstallPendingInstallationDoesNotRequireEnrollment(t *testing.T) {
	h, _ := testHost(t, "linux")
	if _, err := os.Lstat(statedir.InstallFile()); !os.IsNotExist(err) {
		t.Fatalf("fixture: an install record exists (%v)", err)
	}
	pending := []string{
		h.binary,
		h.unitPath,
		filepath.Join(statedir.ConfigDir(), "pending-state"),
	}
	for _, path := range pending {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("pending installation"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var acted []string
	h.stopSessions = func(context.Context, statedir.Install) error { acted = append(acted, "sessions"); return nil }
	h.cleanHome = func(context.Context, statedir.Install) error { acted = append(acted, "home"); return nil }

	if err := h.uninstall(t.Context()); err != nil {
		t.Fatalf("uninstall of a pending installation required enrolled configuration: %v", err)
	}
	for _, path := range pending {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("pending installation item remains: %s (%v)", path, err)
		}
	}
	if _, err := os.Lstat(statedir.Base()); !os.IsNotExist(err) {
		t.Errorf("the pending installation's state directory remains: %v", err)
	}
	if len(acted) != 0 {
		t.Fatalf("uninstall without a record ran the login user's steps %q", acted)
	}
}
