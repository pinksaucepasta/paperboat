//go:build !windows

package hostruntimecmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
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

// A re-pair purges the daemon unit but keeps the system pb: the check's missing unit must not stop the pair before the
// runtime installation that rewrites the unit and the operator record.
func TestRePairAfterPurgeLetsTheMissingUnitThrough(t *testing.T) {
	systemExecutable := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(systemExecutable, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	missing := func() error { return fmt.Errorf("wrapped: %w", localdaemon.ErrSystemServiceMissing) }
	if err := onceSystemInstalled(systemExecutable, missing); err != nil {
		t.Fatalf("missing unit after purge: %v, want nil", err)
	}
}
