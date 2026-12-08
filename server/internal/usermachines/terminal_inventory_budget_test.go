package usermachines

import (
	"testing"
	"time"
)

// GlitchTip GO-6L: the live-inventory budget equalled the 3 s route-health slow
// threshold, so a poll naming one unreachable machine always counted as slow and the
// terminal-sessions route raised a route_latency alert. Keep it with headroom below.
func TestTerminalInventoryBudgetStaysUnderRouteHealthSlow(t *testing.T) {
	const routeHealthSlow = 3 * time.Second // httpapi.routeHealthSlow
	if terminalInventoryObservationBudget > routeHealthSlow-time.Second {
		t.Fatalf("terminal inventory budget %s leaves under 1 s of headroom below the %s slow threshold", terminalInventoryObservationBudget, routeHealthSlow)
	}
}
