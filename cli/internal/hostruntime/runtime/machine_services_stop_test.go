package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
)

func TestMachineServiceDiscoveryFailureWhileStoppingIsNotReported(t *testing.T) {
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
	defer restore()
	// GO-4G as reported: discovery cut off by the daemon's own stop.
	interrupted := errors.Join(machineservices.ErrDiscoveryUnavailable, context.Canceled)
	stopping, cancel := context.WithCancel(t.Context())
	cancel()
	(&runtimeObservationSender{}).observeMachineServiceFailure(stopping, 0, interrupted)
	if len(faults) != 0 {
		t.Fatalf("a stop was reported: %+v", faults)
	}
	(&runtimeObservationSender{}).observeMachineServiceFailure(t.Context(), 0, interrupted)
	expired, done := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer done()
	(&runtimeObservationSender{}).observeMachineServiceFailure(expired, 0, machineservices.ErrDiscoveryUnavailable)
	if len(faults) != 2 {
		t.Fatalf("faults=%+v, want the failure while running and the timed-out one", faults)
	}
}
