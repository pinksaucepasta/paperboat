package runtimeattachment

import (
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// An edge that names its last answer gets what changed since: nothing for unchanged carriers, a rewritten admission, a
// route that is no longer valid at once. An unknown cursor and an edge's new process get the full set.
func TestPullSinceAnswersWhatChangedOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "since")
	if _, err := f.service.Attach(f.ctx, f.proof, f.request); err != nil {
		t.Fatal(err)
	}
	capabilities := []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints, runtimewire.CapabilityEndpointDeltas}
	cursor := ""
	pull := func(since string, complete bool, admitted, removed int) {
		t.Helper()
		answer, err := f.service.PullSince(f.ctx, f.edge, capabilities, since)
		if err != nil {
			t.Fatal(err)
		}
		if answer.Complete != complete || len(*answer.Admissions) != admitted || len(answer.RemovedRouteIDs) != removed || answer.Cursor == "" || answer.Cursor == cursor {
			t.Fatalf("complete %v, %d admitted, %d removed, cursor %q after %q; want %v, %d, %d and a new cursor", answer.Complete, len(*answer.Admissions), len(answer.RemovedRouteIDs), answer.Cursor, cursor, complete, admitted, removed)
		}
		if !complete && (answer.ExpiresAt == nil || time.Until(*answer.ExpiresAt) < time.Minute) {
			t.Fatalf("the kept carriers' deadline = %v", answer.ExpiresAt)
		}
		cursor = answer.Cursor
	}
	pull("", true, 1, 0)
	pull(cursor, false, 0, 0)
	pull("unknown", true, 1, 0)
	// Any write of the stored admission sends it again, whatever it changed.
	f.exec(t, `UPDATE runtime_carrier_attachments SET expires_at=expires_at+interval '1 minute' WHERE route_id=$1 AND edge_node_id=$2`, f.route, f.node)
	pull(cursor, false, 1, 0)
	f.exec(t, `UPDATE control_environments SET desired_state='suspended' WHERE id=$1`, f.env)
	pull(cursor, false, 0, 1)
	pull(cursor, false, 0, 0)
	f.exec(t, `UPDATE control_environments SET desired_state='active' WHERE id=$1`, f.env)
	pull(cursor, false, 1, 0)
	stale := cursor
	pull(cursor, false, 0, 0)
	pull(stale, true, 1, 0) // the edge never received the last answer
}
