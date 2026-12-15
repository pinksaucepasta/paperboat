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

// 1000 identical gateway failures send what the shared flood guard allows, and every page shows one support
// reference of that kind, which the local recorder saw first (it drops the repeats within its window, so a repeat's
// own new reference would be on a page and in no record).
func TestCaptureGatewayFloodSendsOnlyTheFloodAllowanceAndEveryPageShowsARecordedReference(t *testing.T) {
	resetGatewayReferences()
	t.Cleanup(resetGatewayReferences)
	transport := streakReporter(t)
	var first string
	defer InstallFaultObserver(func(_ context.Context, f Fault) {
		if first == "" {
			first = f.SupportReference
		}
	})()
	for range 1000 {
		// Each page has a reference of its own on its request, as splitdns's proxy mints one.
		ctx := supportref.WithContext(context.Background(), supportref.New())
		fault := CaptureGateway(ctx, GatewayUpstream, "", errors.New("PRIVATE upstream refused"))
		if fault.Stage != "gateway_upstream" || fault.Code != "gateway_upstream_failed" || !supportref.Valid(fault.SupportReference) || fault.SupportReference != first {
			t.Fatalf("page shows %#v, want the first recorded reference %q", fault, first)
		}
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
}

// A repeat of the same kind shows the same reference; another kind has its own.
func TestCaptureGatewayKeepsItsStageAndCodeAndOneReferencePerKind(t *testing.T) {
	resetGatewayReferences()
	t.Cleanup(resetGatewayReferences)
	first := CaptureGateway(context.Background(), GatewayRoute, "not_found", nil)
	again := CaptureGateway(context.Background(), GatewayRoute, "not_found", nil)
	other := CaptureGateway(context.Background(), GatewayRoute, "invalid_argument", nil)
	if first.Stage != "gateway_route" || first.Code != "gateway_route_skipped" || first.Cause != "not_found" || first.SupportReference == "" {
		t.Fatalf("fault=%#v", first)
	}
	if again.SupportReference != first.SupportReference || other.SupportReference == first.SupportReference {
		t.Fatalf("repeat=%q first=%q other kind=%q", again.SupportReference, first.SupportReference, other.SupportReference)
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
