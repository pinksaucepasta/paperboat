package errorreport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func resetGatewayReportsForTest() {
	gatewayMu.Lock()
	defer gatewayMu.Unlock()
	clear(gatewaySeen)
	clear(gatewayAt)
}

func TestCaptureGatewayKeepsItsStageAndCodeOncePerKind(t *testing.T) {
	// The once-per-kind memory is process-global; a repeat under -count would find the kind already recorded.
	resetGatewayReportsForTest()
	t.Cleanup(resetGatewayReportsForTest)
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

// A browser-store write deferred to the next retry is an explained wait, not a failure; a certutil killed at its
// bound, even joined with that wait, still is one.
func TestCaptureGatewayDoesNotReportQuietWaitsButKeepsKilledCommands(t *testing.T) {
	ResetGatewayReports()
	t.Cleanup(ResetGatewayReports)
	var seen int
	defer InstallFaultObserver(func(context.Context, Fault) { seen++ })()
	CaptureGateway(context.Background(), GatewayCertificate, "", fmt.Errorf("trust: %w", quietRefusal{}))
	if seen != 0 {
		t.Fatalf("a quiet wait was reported %d times", seen)
	}
	ResetGatewayReports()
	// A real ExitError: the test binary rejects an unknown flag and exits with status 2.
	exit := exec.Command(os.Args[0], "-test.no-such-flag").Run()
	if !errors.As(exit, new(*exec.ExitError)) {
		t.Fatalf("helper process did not end with an exit status: %v", exit)
	}
	killed := fmt.Errorf("certutil -A: %w", exit)
	CaptureGateway(context.Background(), GatewayCertificate, "", errors.Join(quietRefusal{}, killed))
	if seen != 1 {
		t.Fatalf("a killed certutil joined with a wait was reported %d times, want 1", seen)
	}
}
