package tunnel

import (
	"errors"
	"net"
	"slices"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// The link error must not steer callers (an unknown errno cannot veto a resume), yet the report has to name it.
func TestLocalDaemonLostShowsTheCauseToTelemetryOnly(t *testing.T) {
	cause := &net.OpError{Op: "read", Net: "unix", Err: syscall.EACCES}
	err := localDaemonLost(cause)
	if !errors.Is(err, ErrLocalDaemonLost) || errors.Is(err, syscall.EACCES) || err.Error() != ErrLocalDaemonLost.Error()+": "+cause.Error() {
		t.Fatalf("caller-visible error changed: %v", err)
	}
	if chain := reporting.Project(err, reporting.Options{}).ErrorChain; !slices.Contains(chain, "OpError") {
		t.Fatalf("cause did not reach the projection: %v", chain)
	}
}
