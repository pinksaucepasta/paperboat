package errorreport

import (
	"context"
	"testing"
)

func TestCaptureGatewayKeepsItsStageAndCodeOncePerKind(t *testing.T) {
	var seen []Fault
	restore := InstallFaultObserver(func(_ context.Context, f Fault) { seen = append(seen, f) })
	defer restore()
	first := CaptureGateway(context.Background(), ServiceDiscovery, "permission_denied", nil)
	again := CaptureGateway(context.Background(), ServiceDiscovery, "permission_denied", nil)
	if first.Stage != "service_discovery" || first.Code != "discovery_owner_refused" || first.Cause != "permission_denied" || first.SupportReference == "" {
		t.Fatalf("fault=%#v", first)
	}
	if again.SupportReference != first.SupportReference || len(seen) != 1 {
		t.Fatalf("repeat=%#v records=%d", again, len(seen))
	}
}
