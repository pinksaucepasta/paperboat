package machineservices

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// P-26: the snapshot lease was the 90 s offline cutoff while an unchanged host reports every 2-6 minutes, so a served
// port was listed for 90 s after each change and then missing until the next report. An unchanged report renews the
// stored lease only once less than half is left, so half the lease must outlive the longest gap between reports.
func TestSnapshotLeaseOutlivesTheHostReportGap(t *testing.T) {
	offlineAfter := config.Default().UserMachines.OfflineAfter
	lease := LeaseFor(offlineAfter)
	if lease/2 <= wire.MaximumReportGap {
		t.Fatalf("lease %v: half of it does not outlive the %v between an unchanged host's reports", lease, wire.MaximumReportGap)
	}
	if lease < offlineAfter {
		t.Fatalf("lease %v is shorter than the offline cutoff %v", lease, offlineAfter)
	}
}
