//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// L46 (restored from main's TestUninstallRemovesPbBackupLinks): an interrupted command replacement left a pb-owned
// link to the binary beside the pb command behind every uninstall (rollback device check 11-27, macOS). Uninstall
// removes what an interrupted install leaves beside the binary, the unit and the command: the previous copies kept
// aside and the temporary link to the binary. Anything else there, and a file or foreign link of the same name, stays.
func TestUninstallRemovesPbLeftoversBesideTheCommand(t *testing.T) {
	h, _ := testHost(t, "darwin")
	h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	h.link = filepath.Join(filepath.Dir(filepath.Dir(h.unitPath)), "usr-local", "bin", "pb")
	installed(t, h)
	linkDir := filepath.Dir(h.link)
	temporaryLink := filepath.Join(linkDir, ".pb.pb-install-link")
	if err := os.Symlink(h.binary, temporaryLink); err != nil {
		t.Fatal(err)
	}
	asides := []string{
		filepath.Join(filepath.Dir(h.binary), ".pb.pb-install-previous"),
		filepath.Join(filepath.Dir(h.unitPath), ".com.pinksaucepasta.paperboatd.plist.pb-install-previous"),
		filepath.Join(linkDir, ".pb.pb-install-previous"),
	}
	for _, path := range asides {
		if err := os.WriteFile(path, []byte("previous"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	others := filepath.Join(linkDir, ".pb-backup-2") // someone's own previous pb
	if err := os.WriteFile(others, []byte("mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, path := range append([]string{temporaryLink}, asides...) {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("pb's leftover %s remains after uninstall: %v", path, err)
		}
	}
	if _, err := os.Lstat(others); err != nil {
		t.Fatalf("another file beside the command was removed: %v", err)
	}
	// A file, or a link elsewhere, with the temporary's name is not the installer's.
	for _, plant := range []func() error{
		func() error { return os.Symlink("/opt/elsewhere/pb", temporaryLink) },
		func() error { return os.WriteFile(temporaryLink, []byte("mine"), 0o755) },
	} {
		if err := plant(); err != nil {
			t.Fatal(err)
		}
		if err := h.uninstall(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(temporaryLink); err != nil {
			t.Fatalf("a %s not pointing at the service binary was removed: %v", temporaryLink, err)
		}
		if err := os.Remove(temporaryLink); err != nil {
			t.Fatal(err)
		}
	}
}
