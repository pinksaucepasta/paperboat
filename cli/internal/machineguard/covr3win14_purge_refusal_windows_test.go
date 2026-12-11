//go:build windows

package machineguard

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// Inverted gate beside TestPurgeWindowsSucceedsWhenEverythingIsGone: unelevated, Purge must
// refuse before touching the state directory, the trust store or WFP.
func TestCovR3Win14PurgeRefusesWhenNotElevated(t *testing.T) {
	if elevation.IsCurrentProcessElevated() {
		t.Skip("the non-elevated purge refusal only applies to an unelevated process")
	}
	_, covR3win14BeforeErr := os.Lstat(DefaultStateDir)
	covR3win14BeforeExists := covR3win14BeforeErr == nil
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := Purge(ctx)
	if err == nil || err.Error() != "removing the machine guard requires an elevated administrator" {
		t.Fatalf("unelevated Purge: err=%v, want the elevated-administrator refusal", err)
	}
	_, covR3win14AfterErr := os.Lstat(DefaultStateDir)
	covR3win14AfterExists := covR3win14AfterErr == nil
	if covR3win14AfterExists != covR3win14BeforeExists {
		t.Fatalf("unelevated Purge changed the state dir presence: before exists=%v, after exists=%v",
			covR3win14BeforeExists, covR3win14AfterExists)
	}
}
