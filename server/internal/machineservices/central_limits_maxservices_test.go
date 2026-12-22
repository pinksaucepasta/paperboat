package machineservices

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// The check site compares against MaxWorkspaceServices(), which reads limits.Limits.PortNames.
func TestMaxWorkspaceServicesFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.PortNames = 2 })
	if MaxWorkspaceServices() != 2 {
		t.Fatalf("MaxWorkspaceServices() = %d, want 2", MaxWorkspaceServices())
	}
}
