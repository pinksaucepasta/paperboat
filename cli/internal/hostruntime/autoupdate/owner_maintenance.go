package autoupdate

import (
	"time"
)

const (
	ownerMaintenanceSchema  = "paperboat.owner-maintenance/v1"
	BlockedOwnerMaintenance = "owner_maintenance_pending"
)

// OwnerMaintenanceNotice records a bounded local maintenance window for one
// already-eligible owner-class release candidate.
type OwnerMaintenanceNotice struct {
	Schema      string    `json:"schema"`
	CandidateID string    `json:"candidate_id"`
	Version     string    `json:"version"`
	AnnouncedAt time.Time `json:"announced_at"`
	Deadline    time.Time `json:"deadline"`
}

// OwnerMaintenancePendingError means activation is waiting for the locally
// protected workloads to finish. The retained deadline is not permission to interrupt.
// Its text intentionally omits release
// identifiers and versions.
type OwnerMaintenancePendingError struct {
	Notice OwnerMaintenanceNotice
}

func (OwnerMaintenancePendingError) Error() string {
	return "owner maintenance is pending"
}
