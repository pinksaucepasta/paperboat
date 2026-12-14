package localapi

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

// win-diff-3 F1a (ports the deleted TestWindowsAutomaticUpdateStaysPendingWhileConnectionsAreOpen): an open access
// forward keeps paperboatd's automatic update waiting, as an SSH stream does; the restart would cut it.
func TestBusyWaitsForAnOpenForward(t *testing.T) {
	if open := liveconnections.Current(); open.SSH+open.Forwards != 0 {
		t.Skip("another test left a tracked connection open")
	}
	server := &Server{}
	if got := server.Busy(t.Context()); got != (LocalBusy{}) {
		t.Fatalf("idle busy = %+v", got)
	}
	untrack := liveconnections.TrackForward()
	if got := server.Busy(t.Context()); got != (LocalBusy{Busy: true, Reason: BusyForward}) {
		untrack()
		t.Fatalf("busy with an open forward = %+v", got)
	}
	untrack()
	if got := server.Busy(t.Context()); got != (LocalBusy{}) {
		t.Fatalf("busy after the forward closed = %+v", got)
	}
}
