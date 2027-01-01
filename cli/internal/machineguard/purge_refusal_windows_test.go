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
func TestPurgeRefusesWhenNotElevated(t *testing.T) {
	if elevation.IsCurrentProcessElevated() {
		t.Skip("the non-elevated purge refusal only applies to an unelevated process")
	}
	_, testBeforeErr := os.Lstat(DefaultStateDir)
	beforeExists := testBeforeErr == nil
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := Purge(ctx)
	if err == nil || err.Error() != "removing the machine guard requires an elevated administrator" {
		t.Fatalf("unelevated Purge: err=%v, want the elevated-administrator refusal", err)
	}
	_, testAfterErr := os.Lstat(DefaultStateDir)
	afterExists := testAfterErr == nil
	if afterExists != beforeExists {
		t.Fatalf("unelevated Purge changed the state dir presence: before exists=%v, after exists=%v",
			beforeExists, afterExists)
	}
}
