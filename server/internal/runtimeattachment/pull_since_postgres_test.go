package runtimeattachment

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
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

// With a listening hub a pull reads only the carriers something changed about: none at rest, and everything that ends a
// carrier's validity reaches the next pull as fast as reading the whole set does.
func TestPullSinceReadsOnlyWhatChangedOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "journal")
	hub := machineevents.NewHub(f.database.Pool(), f.database.Direct())
	f.service.Events = hub
	listening, stop := context.WithCancel(f.ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for listening.Err() == nil {
			_ = hub.ListenFor(listening, time.Minute)
		}
	}()
	defer func() { stop(); <-stopped }()
	if _, err := f.service.Attach(f.ctx, f.proof, f.request); err != nil {
		t.Fatal(err)
	}
	capabilities := []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints, runtimewire.CapabilityEndpointDeltas}
	cursor := ""
	pull := func() runtimewire.Snapshot {
		t.Helper()
		answer, err := f.service.PullSince(f.ctx, f.edge, capabilities, cursor)
		if err != nil {
			t.Fatal(err)
		}
		cursor = answer.Cursor
		return answer
	}
	held := f.service.heldPull(f.node)
	// wholeSet is when the last pull read everything: the light path leaves it alone.
	wholeSet := func() time.Time { held.mu.Lock(); defer held.mu.Unlock(); return held.fullAt }
	pull()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		before := wholeSet()
		pull()
		if wholeSet().Equal(before) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a resting edge's pull never stopped reading the whole set")
		}
	}
	// until pulls until the answer admits or removes the carrier; the notification arrives a moment after the commit.
	until := func(what string, admitted, removed int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			answer := pull()
			if len(*answer.Admissions) == admitted && len(answer.RemovedRouteIDs) == removed {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the pull never said %d admitted, %d removed", what, admitted, removed)
			}
		}
	}
	for _, change := range []struct{ what, end, restore, id string }{
		{"a suspended environment", `UPDATE control_environments SET desired_state='suspended' WHERE id=$1`, `UPDATE control_environments SET desired_state='active' WHERE id=$1`, f.env},
		{"a machine without a seat", `UPDATE user_machines SET seat_state='released' WHERE id=$1`, `UPDATE user_machines SET seat_state='occupied' WHERE id=$1`, f.machine},
		{"a detached route", `UPDATE control_routes SET desired_state='detached' WHERE id=$1`, `UPDATE control_routes SET desired_state='attached' WHERE id=$1`, f.route},
		{"a suspended account", `UPDATE users SET status='suspended' WHERE id=$1`, `UPDATE users SET status='active' WHERE id=$1`, f.account},
		{"an edge that lost its role", `UPDATE control_tunnel_nodes SET roles='{relay}' WHERE id=$1`, `UPDATE control_tunnel_nodes SET roles='{edge}' WHERE id=$1`, f.node},
	} {
		f.exec(t, change.end, change.id)
		until(change.what, 0, 1)
		f.exec(t, change.restore, change.id)
		until(change.what+", undone", 1, 0)
	}
	// A carrier that ends at a moment nobody writes.
	f.exec(t, `UPDATE runtime_carrier_attachments SET ready=false,expires_at=now()+interval '1 second' WHERE route_id=$1`, f.route)
	until("a rewritten carrier", 1, 0)
	until("an ended carrier", 0, 1)
}
