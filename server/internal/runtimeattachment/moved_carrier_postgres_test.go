package runtimeattachment

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

var movedDeltas = []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityEndpointDeltas}

// registerPreview registers a public preview of the fixture's machine and returns its id.
func (f *regionFixture) registerPreview(t *testing.T, name string) string {
	t.Helper()
	lease := f.prefix + "_" + name
	host := strings.ReplaceAll(lease, "_", "-") + ".preview.example.test"
	f.exec(t, `INSERT INTO preview_leases(id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline)
VALUES($1,$2,$3,$3,$4,'owner_session_moved','foreground','http','127.0.0.1:3000','public',now()+interval '10 minutes')`, lease, "https://"+host, f.account, f.machine)
	if err := f.database.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return endpoints.RegisterPreviewTx(ctx, tx, endpoints.Preview{LeaseID: lease, AccountID: f.account, AgentMachineID: f.machine, AccessMode: "public", Endpoint: "https://" + host})
	}); err != nil {
		t.Fatal(err)
	}
	return lease
}

// newMovedFixture serves a preview on both regions' edges, then moves the workspace's second region away from the backup
// node. It returns the preview and the backup edge's cursors from before the move.
func newMovedFixture(t *testing.T) (f *regionFixture, preview, runtimeCursor, endpointCursor string) {
	t.Helper()
	f = newRegionFixture(t)
	f.request.Capabilities = []string{runtimewire.CapabilityEndpoints}
	next := f.addNode(t, "c1", "rc_"+f.prefix)
	for _, node := range []string{f.node, f.backupNode, next} {
		f.exec(t, `UPDATE control_tunnel_nodes SET endpoints_epoch=process_epoch WHERE id=$1`, node)
	}
	preview = f.registerPreview(t, "open")
	f.attach(t)
	f.exec(t, `UPDATE runtime_carrier_attachments SET ready=true,ever_ready=true WHERE route_id=$1`, f.route)
	runtimePull, err := f.service.PullSince(f.ctx, f.backupEdge, movedDeltas, "")
	if err != nil || len(*runtimePull.Admissions) != 1 || (*runtimePull.Admissions)[0].Draining {
		t.Fatalf("before the move = %+v, %v", runtimePull, err)
	}
	endpointPull, err := f.service.PullEndpoints(f.ctx, f.backupEdge, movedDeltas, "", "", 0)
	if err != nil || len(flatten(endpointPull)) != 1 {
		t.Fatalf("endpoints before the move = %+v, %v", endpointPull, err)
	}
	f.exec(t, `UPDATE endpoint_edge_assignments SET changed_at=now()-interval '1 minute' WHERE endpoint_id=$1`, preview)
	f.exec(t, `UPDATE workspace_edge_sets SET regions=ARRAY[$2,$3]::text[] WHERE scope_id=$1`, f.account, f.ra, "rc_"+f.prefix)
	if nodes, _ := f.attach(t); !slices.Equal(sorted(nodes), sorted([]string{f.node, next})) {
		t.Fatalf("carriers after the move = %v, want %s and %s", nodes, f.node, next)
	}
	return f, preview, runtimePull.Cursor, endpointPull.Cursor
}

// pulls answers the backup edge's two pulls.
func (f *regionFixture) pulls(t *testing.T, runtimeCursor, endpointCursor string) (runtimewire.Snapshot, runtimewire.Snapshot) {
	t.Helper()
	carriers, err := f.service.PullSince(f.ctx, f.backupEdge, movedDeltas, runtimeCursor)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := f.service.PullEndpoints(f.ctx, f.backupEdge, movedDeltas, endpointCursor, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return carriers, routes
}

// A machine that moves to other edges leaves its old edge the carrier and the routes it serves, marked draining, for at
// most DrainLimit: the edge lets what is open there finish (12-23: every open stream was cut at the move). No new route
// goes there, nothing counts that edge as serving, and moving back ends the drain on the same carrier session.
func TestMovedMachineKeepsItsOldCarrierDrainingOnPostgres(t *testing.T) {
	f, preview, runtimeCursor, endpointCursor := newMovedFixture(t)
	carriers, routes := f.pulls(t, runtimeCursor, endpointCursor)
	if len(*carriers.Admissions) != 1 || !(*carriers.Admissions)[0].Draining || len(carriers.RemovedRouteIDs) != 0 {
		t.Fatalf("the old edge's carrier after the move = %+v", carriers)
	}
	if got := flatten(routes); len(got) != 1 || got[0].EndpointID != preview || !got[0].Draining || len(routes.RemovedRouteIDs) != 0 {
		t.Fatalf("the old edge's routes after the move = %+v", routes)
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
	assigned := func(endpoint string) (there bool) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT EXISTS(SELECT 1 FROM endpoint_edge_assignments WHERE endpoint_id=$1 AND edge_node_id=$2 AND desired='active')`, endpoint, f.backupNode).Scan(&there); err != nil {
			t.Fatal(err)
		}
		return there
	}
	if later := f.registerPreview(t, "later"); assigned(later) || !assigned(preview) {
		t.Fatalf("on the old edge: new preview %v, open preview %v; want only the open one", assigned(later), assigned(preview))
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
	carriers, _ = f.pulls(t, "", "")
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
			f, preview, runtimeCursor, endpointCursor := newMovedFixture(t)
			carriers, routes := f.pulls(t, runtimeCursor, endpointCursor)
			if len(*carriers.Admissions) != 1 || len(flatten(routes)) != 1 {
				t.Fatalf("while draining = %+v and %+v", carriers, routes)
			}
			f.exec(t, `UPDATE endpoint_edge_assignments SET changed_at=now()-interval '1 minute' WHERE endpoint_id=$1`, preview)
			f.exec(t, query, f.machine)
			ended, routes := f.pulls(t, carriers.Cursor, routes.Cursor)
			if !slices.Equal(ended.RemovedRouteIDs, []string{f.route}) || len(*ended.Admissions) != 0 || !slices.Equal(routes.RemovedRouteIDs, []string{preview}) {
				t.Fatalf("after %s = %+v and %+v, want the carrier and its routes withdrawn", name, ended, routes)
			}
		})
	}
	t.Run("preview stopped", func(t *testing.T) {
		f, preview, _, _ := newMovedFixture(t)
		routes, err := f.service.PullEndpoints(f.ctx, f.backupEdge, movedDeltas, "", "", 0)
		if err != nil || len(flatten(routes)) != 1 {
			t.Fatalf("while draining = %+v, %v", routes, err)
		}
		f.exec(t, `UPDATE preview_leases SET terminal_state='stopped',stopped_at=now() WHERE id=$1`, preview)
		if routes, err = f.service.PullEndpoints(f.ctx, f.backupEdge, movedDeltas, routes.Cursor, "", 0); err != nil || !slices.Equal(routes.RemovedRouteIDs, []string{preview}) {
			t.Fatalf("after the stop = %+v, %v", routes, err)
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
