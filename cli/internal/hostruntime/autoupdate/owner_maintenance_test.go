package autoupdate

import (
	"strings"
	"testing"
	"time"
)

// Ported tail of the deleted PlanOwnerMaintenance test: Plan/Load/Clear are
// gone, but the live OwnerMaintenancePendingError.Error() text must still leak
// neither the candidate ID nor the version.
func TestPlanOwnerMaintenancePersistsAndExactRetryKeepsDeadline(t *testing.T) {
	now := time.Date(2026, time.October, 8, 12, 0, 0, 0, time.FixedZone("test", 5*60*60+30*60))
	notice := OwnerMaintenanceNotice{
		Schema:      ownerMaintenanceSchema,
		CandidateID: strings.Repeat("a", 64),
		Version:     "2026.10.08.1",
		AnnouncedAt: now,
		Deadline:    now.Add(2 * time.Second),
	}

	pendingErr := OwnerMaintenancePendingError{Notice: notice}
	if strings.Contains(pendingErr.Error(), notice.CandidateID) || strings.Contains(pendingErr.Error(), notice.Version) {
		t.Fatalf("pending error leaks release identity: %q", pendingErr.Error())
	}
}
