package runtime

import (
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// The server keeps announced services for a lease sized from wire.MaximumReportGap: the jittered
// heartbeat must stay within that gap, or the host's ports drop out between reports.
func TestObservationHeartbeatStaysWithinTheServicesReportGap(t *testing.T) {
	if longest := runtimeObservationHeartbeat * 3 / 2; longest > wire.MaximumReportGap {
		t.Fatalf("an unchanged host may go %v between reports, more than the server's assumed %v", longest, wire.MaximumReportGap)
	}
}
