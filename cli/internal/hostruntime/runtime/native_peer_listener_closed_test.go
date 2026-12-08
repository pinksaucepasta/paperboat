//go:build darwin || linux || windows

package runtime

import (
	"context"
	"net"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

type listenerStageFailure struct {
	stage string
	cause error
}

func (e listenerStageFailure) Error() string {
	return "native peer listener could not accept a connection"
}
func (e listenerStageFailure) Unwrap() error           { return e.cause }
func (e listenerStageFailure) DiagnosticStage() string { return e.stage }
func (e listenerStageFailure) DiagnosticCode() string  { return "native_private_failed" }

func TestPeerStateDoesNotReportOurOwnClosedListener(t *testing.T) {
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
	defer restore()
	service := &productionNativePeerService{}
	closed := listenerStageFailure{stage: "listener_accept", cause: net.ErrClosed}
	service.recordPeerState(t.Context(), nil, closed)
	if len(faults) != 0 {
		t.Fatalf("our own listener close was reported: %+v", faults)
	}
	if service.LastError() != error(closed) {
		t.Fatalf("the service forgot that its listener is down: %v", service.LastError())
	}
	// The rebuild failing, or an accept failing for another reason, is still a break.
	service.recordPeerState(t.Context(), nil, listenerStageFailure{stage: "listener_bind", cause: net.ErrClosed})
	service.recordPeerState(t.Context(), nil, listenerStageFailure{stage: "listener_accept", cause: syscall.EIO})
	if len(faults) != 2 {
		t.Fatalf("faults=%+v, want the failed rebuild and the failed accept", faults)
	}
}
