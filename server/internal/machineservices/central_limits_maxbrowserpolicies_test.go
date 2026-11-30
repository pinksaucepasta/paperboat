package machineservices

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// The check site compares against MaxBrowserPolicies(), which reads limits.Limits.ServiceBrowserPolicies.
func TestMaxBrowserPoliciesFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.ServiceBrowserPolicies = 2 })
	if MaxBrowserPolicies() != 2 {
		t.Fatalf("MaxBrowserPolicies() = %d, want 2", MaxBrowserPolicies())
	}
}
