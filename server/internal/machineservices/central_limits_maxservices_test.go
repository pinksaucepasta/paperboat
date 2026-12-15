package machineservices

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// The check site compares against MaxPortNames(), which reads limits.Limits.PortNames.
func TestMaxPortNamesFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.PortNames = 2 })
	if MaxPortNames() != 2 {
		t.Fatalf("MaxPortNames() = %d, want 2", MaxPortNames())
	}
}
