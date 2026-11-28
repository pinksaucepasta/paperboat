package errorreport

import (
	"context"
	"testing"
)

func TestCaptureGatewayKeepsItsStageAndCodeOncePerKind(t *testing.T) {
	var seen []Fault
	restore := InstallFaultObserver(func(_ context.Context, f Fault) { seen = append(seen, f) })
	defer restore()
	first := CaptureGateway(context.Background(), GatewayRoute, "not_found", nil)
	again := CaptureGateway(context.Background(), GatewayRoute, "not_found", nil)
	if first.Stage != "gateway_route" || first.Code != "gateway_route_skipped" || first.Cause != "not_found" || first.SupportReference == "" {
		t.Fatalf("fault=%#v", first)
	}
	if again.SupportReference != first.SupportReference || len(seen) != 1 {
		t.Fatalf("repeat=%#v records=%d", again, len(seen))
	}
}
