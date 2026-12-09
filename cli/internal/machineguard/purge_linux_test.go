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
	p.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		if name == "nft" && args[0] == "list" {
			return nil, nil // the table exists
		}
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
}
