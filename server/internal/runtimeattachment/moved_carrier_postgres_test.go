package runtimeattachment

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

var movedCapabilities = []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}

// registerLease registers a public temporary tunnel of the fixture's machine and returns its id.
func (f *regionFixture) registerLease(t *testing.T, name string) string {
	t.Helper()
	lease := f.prefix + "_" + name
	host := strings.ReplaceAll(lease, "_", "-") + ".tunnel.example.test"
	f.lease(t, testutil.LeasedTunnel{ID: lease, Host: host})
	return lease
}

// newMovedFixture serves a temporary tunnel on both regions' edges, then moves the workspace's second region away from the backup
// node. It returns the tunnel's route and the backup edge's carrier cursor from before the move.
func newMovedFixture(t *testing.T) (f *regionFixture, leased, runtimeCursor string) {
	t.Helper()
	f = newRegionFixture(t)
	f.request.Capabilities = movedCapabilities
	next := f.addNode(t, "c1", "rc_"+f.prefix)
	for _, node := range []string{f.node, f.backupNode, next} {
		f.exec(t, `UPDATE control_tunnel_nodes SET endpoints_epoch=process_epoch,tunnel_endpoints_epoch=process_epoch WHERE id=$1`, node)
	}
	leased = f.registerLease(t, "open")
	f.attach(t)
	f.exec(t, `UPDATE runtime_carrier_attachments SET ready=true,ever_ready=true WHERE route_id=$1`, f.route)
	runtimePull, err := f.service.PullSince(f.ctx, f.backupEdge, movedCapabilities, "")
	if err != nil || len(*runtimePull.Admissions) != 1 || (*runtimePull.Admissions)[0].Draining {
		t.Fatalf("before the move = %+v, %v", runtimePull, err)
	}
	f.exec(t, `UPDATE workspace_edge_sets SET regions=ARRAY[$2,$3]::text[] WHERE scope_id=$1`, f.account, f.ra, "rc_"+f.prefix)
	if nodes, _ := f.attach(t); !slices.Equal(sorted(nodes), sorted([]string{f.node, next})) {
		t.Fatalf("carriers after the move = %v, want %s and %s", nodes, f.node, next)
	}
	return f, leased, runtimePull.Cursor
}

// pulls answers the backup edge's carrier pull.
func (f *regionFixture) pulls(t *testing.T, cursor string) runtimewire.Snapshot {
	t.Helper()
	carriers, err := f.service.PullSince(f.ctx, f.backupEdge, movedCapabilities, cursor)
	if err != nil {
		t.Fatal(err)
	}
	return carriers
}

// assigned reports whether the backup edge still holds the temporary tunnel's route.
func (f *regionFixture) assigned(t *testing.T, lease string) (there bool) {
	t.Helper()
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT EXISTS(SELECT 1 FROM endpoint_edge_assignments WHERE endpoint_id=$1 AND edge_node_id=$2 AND desired='active')`, lease, f.backupNode).Scan(&there); err != nil {
		t.Fatal(err)
	}
	return there
}

// A machine that moves to other edges leaves its old edge the carrier and the routes it serves, marked draining, for at
// most DrainLimit: the edge lets what is open there finish (12-23: every open stream was cut at the move). No new route
// goes there, nothing counts that edge as serving, and moving back ends the drain on the same carrier session.
func TestMovedMachineKeepsItsOldCarrierDrainingOnPostgres(t *testing.T) {
	f, leased, runtimeCursor := newMovedFixture(t)
	carriers := f.pulls(t, runtimeCursor)
	if len(*carriers.Admissions) != 1 || !(*carriers.Admissions)[0].Draining || len(carriers.RemovedRouteIDs) != 0 {
		t.Fatalf("the old edge's carrier after the move = %+v", carriers)
	}
	if !f.assigned(t, leased) {
		t.Fatal("the old edge lost the open temporary tunnel's route")
	}
	session := (*carriers.Admissions)[0].Binding.SessionID
	var left time.Duration
	var seconds float64
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT extract(epoch FROM drain_until-now()) FROM runtime_carrier_attachments WHERE edge_node_id=$1`, f.backupNode).Scan(&seconds); err != nil {
		t.Fatal(err)
	}
	if left = time.Duration(seconds * float64(time.Second)); left <= 0 || left > runtimewire.DrainLimit {
		t.Fatalf("drain ends in %v, want at most %v", left, runtimewire.DrainLimit)
	}
	if later := f.registerLease(t, "later"); f.assigned(t, later) || !f.assigned(t, leased) {
		t.Fatalf("on the old edge: new temporary tunnel %v, open temporary tunnel %v; want only the open one", f.assigned(t, later), f.assigned(t, leased))
	}
	// A second attach neither ends nor extends the drain.
	f.attach(t)
	var again float64
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT extract(epoch FROM drain_until-now()) FROM runtime_carrier_attachments WHERE edge_node_id=$1`, f.backupNode).Scan(&again); err != nil || again > seconds {
		t.Fatalf("drain after another attach = %v (was %v), %v", again, seconds, err)
	}
	// Moved back.
	f.exec(t, `UPDATE workspace_edge_sets SET regions=ARRAY[$2,$3]::text[] WHERE scope_id=$1`, f.account, f.ra, f.rb)
	f.attach(t)
	carriers = f.pulls(t, "")
	if len(*carriers.Admissions) != 1 || (*carriers.Admissions)[0].Draining || (*carriers.Admissions)[0].Binding.SessionID != session {
		t.Fatalf("moved back = %+v, want session %s and no drain", *carriers.Admissions, session)
	}
}

// Only the move is waited for: what ends a live carrier or route ends a draining one at once, and so do its own limit
// and its loss. A carrier that never served is not kept at all.
func TestDrainingCarrierEndsAtOnceOnPostgres(t *testing.T) {
	for name, query := range map[string]string{
		"machine revoked":   `UPDATE user_machines SET revoked_at=now() WHERE id=$1`,
		"account suspended": `UPDATE users SET status='suspended' WHERE id=(SELECT user_id FROM user_machines WHERE id=$1)`,
		"drain limit":       `UPDATE runtime_carrier_attachments SET drain_until=now() WHERE machine_id=$1 AND drain_until IS NOT NULL`,
		"carrier lost":      `UPDATE runtime_carrier_attachments SET ready=false WHERE machine_id=$1 AND drain_until IS NOT NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			f, _, runtimeCursor := newMovedFixture(t)
			carriers := f.pulls(t, runtimeCursor)
			if len(*carriers.Admissions) != 1 {
				t.Fatalf("while draining = %+v", carriers)
			}
			f.exec(t, query, f.machine)
			ended := f.pulls(t, carriers.Cursor)
			if !slices.Equal(ended.RemovedRouteIDs, []string{f.route}) || len(*ended.Admissions) != 0 {
				t.Fatalf("after %s = %+v, want the carrier withdrawn", name, ended)
			}
		})
	}
	t.Run("temporary tunnel stopped", func(t *testing.T) {
		f, leased, _ := newMovedFixture(t)
		if !f.assigned(t, leased) {
			t.Fatal("the draining edge does not hold the route")
		}
		f.exec(t, `UPDATE endpoint_edge_assignments SET changed_at=now()-interval '1 minute' WHERE endpoint_id=$1`, leased)
		before, err := f.service.TunnelChanges(f.ctx, f.backupEdge, movedCapabilities, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		f.endLease(t, leased)
		told, err := f.service.TunnelChanges(f.ctx, f.backupEdge, movedCapabilities, before.Cursor, 0)
		if route := (testutil.LeasedTunnel{ID: leased}).Route(); err != nil || !slices.Equal(told.RouteIDs, []string{route}) {
			t.Fatalf("after the stop = %+v, %v; want %s named to the draining edge", told, err, route)
		}
	})
	t.Run("never served", func(t *testing.T) {
		f := newRegionFixture(t)
		f.addNode(t, "c1", "rc_"+f.prefix)
		f.attach(t)
		f.exec(t, `UPDATE workspace_edge_sets SET regions=ARRAY[$2,$3]::text[] WHERE scope_id=$1`, f.account, f.ra, "rc_"+f.prefix)
		f.attach(t)
		if held := f.held(t); slices.Contains(held, f.backupNode) {
			t.Fatalf("a carrier that was never ready is kept: %v", held)
		}
	})
}
