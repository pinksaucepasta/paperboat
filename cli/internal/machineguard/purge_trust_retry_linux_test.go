//go:build linux

package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Restored from main 15fc66e584 uninstall_linux_test.go TestUninstallLinuxRetainsDenyAndRetriesTrustRemoval: a purge
// whose trust update failed keeps the root records and names the retry, and the retry finishes the trust removal
// from them. Main's partial uninstall kept the default-deny unit and reservations for good; the one-service purge
// removes the deny table and all state by design (purge_linux.go: "a purge removes it"), so that half is gone.
func TestPurgeLinuxRetriesTrustRemovalAfterAFailedUpdate(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the guard's state locks need a root-owned state directory")
	}
	root := t.TempDir()
	p := linuxPurge{StateDir: testStateDir(t), RuntimeDir: filepath.Join(root, "run"), TrustDir: filepath.Join(root, "trust")}
	p.SweepDirs = []string{p.TrustDir}
	if err := os.MkdirAll(p.TrustDir, 0o755); err != nil {
		t.Fatal(err)
	}
	owned := createOwnedRootFixture(t, p.StateDir, "pprbt")
	trustFile := linuxOwnedTrustPath(p.TrustDir, "pprbt")
	if err := os.WriteFile(trustFile, owned.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	failTrust := true
	updates := 0
	p.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "update-ca-certificates" {
			updates++
			if failTrust {
				return nil, errors.New("interrupted trust update")
			}
		}
		return nil, nil
	}
	err := purgeLinux(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), "retry") {
		t.Fatalf("partial purge err = %v, want the retry named", err)
	}
	if _, err := os.Lstat(trustFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned trust file left: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(owned.directory, "rootCA.pem")); err != nil {
		t.Fatalf("the root record a retry needs was removed: %v", err)
	}
	failTrust, updates = false, 0
	if err := purgeLinux(context.Background(), p); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if updates != 1 {
		t.Fatalf("the retry ran the trust update %d times, want once", updates)
	}
	if _, err := os.Lstat(p.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state left after a successful retry: %v", err)
	}
	if err := purgeLinux(context.Background(), p); err != nil {
		t.Fatalf("repeat purge: %v", err)
	}
}
