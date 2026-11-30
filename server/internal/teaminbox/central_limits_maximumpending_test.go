package teaminbox

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// The check site compares against MaximumPending(), which reads limits.Limits.PendingInvites.
func TestMaximumPendingFollowsCentralLimit(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.PendingInvites = 2 })
	if MaximumPending() != 2 {
		t.Fatalf("MaximumPending() = %d, want 2", MaximumPending())
	}
}
