package errorreport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// 1000 identical gateway failures send what the shared flood guard allows (its burst for one key), and every page
// still gets its own support reference, recorded locally so a user who quotes it can be found.
func TestCaptureGatewayFloodSendsOnlyTheFloodAllowanceAndEveryPageHasAReference(t *testing.T) {
	transport := streakReporter(t)
	recorded := map[string]bool{}
	defer InstallFaultObserver(func(_ context.Context, f Fault) { recorded[f.SupportReference] = true })()
	references := map[string]bool{}
	for range 1000 {
		fault := CaptureGateway(context.Background(), GatewayUpstream, "", errors.New("PRIVATE upstream refused"))
		if fault.Stage != "gateway_upstream" || fault.Code != "gateway_upstream_failed" || !supportref.Valid(fault.SupportReference) {
			t.Fatalf("fault=%#v", fault)
		}
		references[fault.SupportReference] = true
	}
	allowed, guard := 0, reporting.NewFloodGuard("")
	for range 1000 {
		if ok, _ := guard.Admit("one key"); ok {
			allowed++
		}
	}
	if len(transport.events) != allowed || allowed == 0 {
		t.Fatalf("1000 identical failures sent %d events, want the flood guard's allowance %d", len(transport.events), allowed)
	}
	if len(references) != 1000 || len(recorded) != 1000 {
		t.Fatalf("pages got %d distinct references, %d recorded locally, want 1000 each", len(references), len(recorded))
	}
}

// A browser-store write deferred to the next retry is an explained wait, not a failure; a certutil killed at its
// bound, even joined with that wait, still is one.
func TestCaptureGatewayDoesNotReportQuietWaitsButKeepsKilledCommands(t *testing.T) {
	var seen int
	defer InstallFaultObserver(func(context.Context, Fault) { seen++ })()
	CaptureGateway(context.Background(), GatewayCertificate, "", fmt.Errorf("trust: %w", quietRefusal{}))
	if seen != 0 {
		t.Fatalf("a quiet wait was reported %d times", seen)
	}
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
