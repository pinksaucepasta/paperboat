package tailnet

import (
	"testing"
	"time"
)

// One probe sweep that scores nothing (CPU-starved probes) inside the heard window keeps the selected
// relay reported; once the selection is no longer held, the unusable state is reported as before.
func TestRegionalUnscoredSweepKeepsHeldSelection(t *testing.T) {
	now := time.Now()
	selection := regionalSelection{offered: "node-a"}
	selection.commit("node-a", now.Add(-2*time.Second))
	if selection.current() != "node-a" {
		t.Fatalf("setup: selection = %q", selection.current())
	}
	held := RegionalStatus{NodeID: "node-a", Region: "eu", BackupNodeID: "node-b", Redundancy: RedundancyAvailable, CombinedRTT: 20 * time.Millisecond, Reason: "selected"}

	for _, reason := range []string{"no_mutually_reachable_node", "promotion_not_acknowledged"} {
		got := regionalUnscoredStatus(held, &selection, now, reason, map[string]string{"node-a": "timeout"})
		if got.NodeID != "node-a" || got.Region != "eu" || got.BackupNodeID != "node-b" || got.Redundancy != RedundancyAvailable || got.Reason != reason {
			t.Fatalf("%s within the heard window: got %+v, want node-a kept", reason, got)
		}
		a := &Authority{}
		a.relay.recovery = &regionalRecovery{peerID: "machine_test", status: got}
		if s := a.RegionalStatus(); s.NodeID != "node-a" || s.Redundancy == RedundancyNone {
			t.Fatalf("%s: RegionalStatus = %+v, want the held relay", reason, s)
		}
	}

	// Past the heard window the selection is no longer proven: unusable.
	late := now.Add(regionalHeardWindow)
	if got := regionalUnscoredStatus(held, &selection, late, "no_mutually_reachable_node", nil); got.NodeID != "" || got.Redundancy != RedundancyNone {
		t.Fatalf("after the heard window: got %+v, want cleared", got)
	}
	// A status already cleared by an authority fact (expired or withdrawn set) is not resurrected.
	cleared := RegionalStatus{Redundancy: RedundancyNone, Reason: "no_authorized_common_node"}
	if got := regionalUnscoredStatus(cleared, &selection, now, "no_mutually_reachable_node", nil); got.NodeID != "" {
		t.Fatalf("after withdrawal: got %+v, want cleared", got)
	}
}
