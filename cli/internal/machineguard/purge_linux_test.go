//go:build linux

package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Purge is runtime cleanup only: no systemctl, the nft table and orphaned owned trust go, then state.
func TestPurgeLinuxRemovesRuntimeStateWithoutUnits(t *testing.T) {
	root := t.TempDir()
	p := linuxPurge{StateDir: filepath.Join(root, "state"), RuntimeDir: filepath.Join(root, "run"), TrustDir: filepath.Join(root, "trust")}
	p.SweepDirs = []string{p.TrustDir}
	// No state directory: its lifecycle lock needs root-owned ancestors (covered on root runners).
	for _, dir := range []string{p.RuntimeDir, p.TrustDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	orphan := filepath.Join(p.TrustDir, "paperboat-machineguard-0123.crt")
	if err := os.WriteFile(orphan, []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	tableGone := false
	p.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		if name == "nft" && args[0] == "list" && tableGone {
			return nil, errors.New("No such file or directory")
		}
		tableGone = tableGone || name == "nft" && args[0] == "delete"
		return nil, nil
	}
	if err := purgeLinux(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	if strings.Contains(joined, "systemctl") || !strings.Contains(joined, "nft delete table inet "+guardTable) || !strings.Contains(joined, "update-ca-certificates --fresh") {
		t.Fatalf("calls = %v", calls)
	}
	for _, path := range []string{orphan, p.StateDir, p.RuntimeDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left: %v", path, err)
		}
	}
	// pb uninstall run again (or after a partial failure) finds everything gone and succeeds without removing more.
	calls = nil
	if err := purgeLinux(context.Background(), p); err != nil {
		t.Fatalf("second purge: %v", err)
	}
	if joined := strings.Join(calls, "\n"); strings.Contains(joined, "delete") || strings.Contains(joined, "update-ca-certificates") {
		t.Fatalf("second purge changed the system: %v", calls)
	}
}

// A guard still serving holds its state lock: the purge refuses before the nft table, trust or socket go.
func TestPurgeLinuxRefusesWhileTheGuardRuns(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the guard's state locks need a root-owned state directory")
	}
	root := t.TempDir()
	p := linuxPurge{StateDir: testStateDir(t), RuntimeDir: filepath.Join(root, "run"), TrustDir: filepath.Join(root, "trust")}
	if err := os.MkdirAll(p.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	guard, err := lockState(filepath.Join(p.StateDir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	var calls []string
	p.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name)
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := purgeLinux(ctx, p); err == nil || !strings.Contains(err.Error(), "has not stopped") {
		t.Fatalf("purge err = %v, want the guard-running refusal", err)
	}
	if len(calls) != 0 {
		t.Fatalf("purge ran %v while the guard serves", calls)
	}
	if _, err := os.Stat(p.RuntimeDir); err != nil {
		t.Fatalf("socket directory removed under a running guard: %v", err)
	}
}
