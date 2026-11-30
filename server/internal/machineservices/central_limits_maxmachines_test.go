package machineservices

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// The check site compares against MaxMachines(), which reads limits.Limits.MachinesPerService.
func TestMaxMachinesFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.MachinesPerService = 2 })
	if MaxMachines() != 2 {
		t.Fatalf("MaxMachines() = %d, want 2", MaxMachines())
	}
}
