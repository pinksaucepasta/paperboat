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

// Restored from main 15fc66e584 purge_linux_test.go TestPurgeLinuxRetainsStateAndKeepsErrorsWhenTrustUpdateFails: a
// failed trust update keeps the guard's state (the records a retry needs), reports every failure and says the state
// was kept. Main's second failure (the guard units' removal) is gone with the units; the orphan sweep's own trust
// update is the second failure here.
func TestPurgeLinuxRetainsStateAndKeepsErrorsWhenTrustUpdateFails(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the guard's state locks need a root-owned state directory")
	}
	root := t.TempDir()
	p := linuxPurge{StateDir: testStateDir(t), RuntimeDir: filepath.Join(root, "run"), TrustDir: filepath.Join(root, "trust")}
	p.SweepDirs = []string{p.TrustDir}
	for _, dir := range []string{p.RuntimeDir, p.TrustDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	reservations := filepath.Join(p.StateDir, "reservations.json")
	if err := os.WriteFile(reservations, []byte(`{"ips":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	owned := createOwnedRootFixture(t, p.StateDir, "pprbt")
	trustFile := linuxOwnedTrustPath(p.TrustDir, "pprbt")
	if err := os.WriteFile(trustFile, owned.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(p.TrustDir, "paperboat-machineguard-orphan.crt")
	if err := os.WriteFile(orphan, []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	trustErr, sweepErr := errors.New("update-ca-certificates interrupted"), errors.New("update-ca-certificates --fresh interrupted")
	p.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch strings.Join(append([]string{name}, args...), " ") {
		case "update-ca-certificates":
			return nil, trustErr
		case "update-ca-certificates --fresh":
			return nil, sweepErr
		}
		return nil, nil
	}
	err := purgeLinux(context.Background(), p)
	if !errors.Is(err, trustErr) || !errors.Is(err, sweepErr) {
		t.Fatalf("purge error = %v, want both trust update failures", err)
	}
	if !strings.Contains(err.Error(), "retained") {
		t.Fatalf("purge error %q does not say the state was kept", err)
	}
	for _, path := range []string{trustFile, orphan} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("owned trust file %s left: %v", path, err)
		}
	}
	for _, path := range []string{reservations, filepath.Join(owned.directory, "rootCA.pem")} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("state %s removed after a failed trust update: %v", path, err)
		}
	}
}
