//go:build !windows

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPairingChecksTheDaemonOnlyWhereASystemPbExists(t *testing.T) {
	failure := errors.New("daemon check failed")
	check := func() error { return failure }
	systemExecutable := filepath.Join(t.TempDir(), "pb")
	if err := onceSystemInstalled(systemExecutable, check); err != nil {
		t.Fatalf("never installed: %v", err)
	}
	if err := os.WriteFile(systemExecutable, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := onceSystemInstalled(systemExecutable, check); !errors.Is(err, failure) {
		t.Fatalf("installed: %v, want the check's error", err)
	}
}
