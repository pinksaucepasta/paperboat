// Package endpoints owns the shared endpoint engine (PLAN 3a): tunnels are endpoints
// whose routes are served by their agent (the enrolled machine's daemon) over the runtime carriers
// that agent already holds to each edge of its workspace's edge set. An endpoint never opens a
// carrier: the reconciler assigns its routes to every edge where the agent's carrier can serve
// endpoint streams, the edge pulls those assignments with its runtime snapshot and reports what it
// observes.
package endpoints

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/keyedlock"
)

var ErrInvalid = errors.New("invalid endpoint")

// liveEndpoint is the SQL predicate for an endpoint that should be served now.
const liveEndpoint = `e.desired_state='active' AND EXISTS(SELECT 1 FROM tunnels t WHERE t.id=e.tunnel_id AND ` + liveTunnel + `)`

// liveTunnel is the SQL predicate (over tunnels t) for a tunnel that should be served now.
const liveTunnel = `t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())`

// ReconcileAgentTx makes the agent's assignments match its live endpoints times the runtime
// carriers it holds that can serve endpoints. A changed carrier session or edge epoch fences the
// assignment (new generation, not ready until the edge observes it again).
func ReconcileAgentTx(ctx context.Context, tx *db.Tx, machineID string) error {
	return reconcileTx(ctx, tx, machineID, "")
}

// ReconcileEndpointTx is ReconcileAgentTx for one endpoint of the agent: what a new or changed tunnel needs.
// Reconciling every live endpoint of the machine for each create read all N leases and tunnels the daemon renews
// and the edge observes, so creates cost O(N) and cancelled each other under SERIALIZABLE (F21-168: 12% of the
// creates failed at ~400 live links). Temporary and lasting tunnels use this one statement.
func ReconcileEndpointTx(ctx context.Context, tx *db.Tx, machineID, endpointID string) error {
	if endpointID == "" {
		return ErrInvalid
	}
	return reconcileTx(ctx, tx, machineID, endpointID)
}

// machineWriters queues local writes to one machine's carriers and routes before they take a database
// connection. The corresponding machine row lock orders the writes across server processes. Prior art: Headscale funnels node writes through one writer
// (hscontrol/state/node_store.go NodeStore.writeQueue); NetBird locks the rows it writes (store.LockingStrengthUpdate).
var machineWriters keyedlock.Locks

// LockMachine waits, until ctx ends, for the right to write machineID's carrier and route rows, and returns its release.
// Take it before the transaction begins.
func LockMachine(ctx context.Context, machineID string) (func(), error) {
	return machineWriters.Lock(ctx, machineID)
}

func reconcileTx(ctx context.Context, tx *db.Tx, machineID, endpointID string) error {
	// Callers that write a machine's routes hold LockMachine (runtime attach, tunnel changes), so its
	// carrier report and a reconcile queue instead of aborting each other with 40001 (prod 2026-11-20: 18 in 30 min).
	// Read live resources by owner before joining their projections: a machine's endpoints include those of every ended
	// temporary tunnel, retained for delayed accounting.
	liveEndpoints := `SELECT e.id,e.tunnel_id FROM tunnels t JOIN endpoints e ON e.tunnel_id=t.id
WHERE t.created_by_host_id=$1 AND ` + liveTunnel + `
AND e.agent_machine_id=$1 AND e.desired_state='active'`
	if endpointID != "" {
		liveEndpoints = `SELECT e.id,e.tunnel_id FROM endpoints e WHERE e.agent_machine_id=$1 AND e.id=$2 AND ` + liveEndpoint
	}
	_, err := tx.Exec(ctx, `WITH live_endpoints AS (`+liveEndpoints+`), desired AS (
SELECT DISTINCT ON (r.id,a.edge_node_id) r.id route_id,e.id endpoint_id,a.edge_node_id,a.edge_process_epoch,a.session_id
FROM live_endpoints e JOIN endpoint_routes r ON r.endpoint_id=e.id
JOIN tunnels owner ON owner.id=e.tunnel_id
JOIN runtime_carrier_attachments a ON a.machine_id=$1 AND a.agent_capabilities @> ARRAY['endpoints','tunnel_endpoints']::text[]
-- The nodes are those of the workspace the tunnel was made in, whichever other carriers the machine holds.
 AND paperboat.node_edge_eligible_core(a.edge_node_id,owner.account_id,owner.owner_team_id)
-- An edge the machine moved away from keeps the routes it serves until its drain ends, and gets no new one.
WHERE a.drain_until IS NULL OR (a.ready AND a.drain_until>now() AND EXISTS(SELECT 1 FROM endpoint_edge_assignments k
 WHERE k.route_id=r.id AND k.edge_node_id=a.edge_node_id AND k.carrier_session_id=a.session_id AND k.desired='active'))
ORDER BY r.id,a.edge_node_id,a.active DESC
), upserted AS (
INSERT INTO endpoint_edge_assignments AS x(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation)
-- It starts at the time: an edge refuses a certificate that names an older assignment than the one it has, and a resumed
-- tunnel gets new assignments for the certificate it already uses.
SELECT route_id,endpoint_id,edge_node_id,edge_process_epoch,session_id,(extract(epoch FROM clock_timestamp())*1000)::bigint FROM desired ORDER BY route_id,edge_node_id
ON CONFLICT(route_id,edge_node_id) DO UPDATE SET
 generation=x.generation+1,observed_ready=false,
 -- A handover to another carrier on the same edge keeps the old one for the overlap (migration 228).
 previous_carrier_session_id=CASE WHEN x.desired='active' AND x.edge_process_epoch=EXCLUDED.edge_process_epoch AND x.carrier_session_id<>EXCLUDED.carrier_session_id THEN x.carrier_session_id ELSE x.previous_carrier_session_id END,
 previous_generation=CASE WHEN x.desired='active' AND x.edge_process_epoch=EXCLUDED.edge_process_epoch AND x.carrier_session_id<>EXCLUDED.carrier_session_id THEN x.generation ELSE x.previous_generation END,
 edge_process_epoch=EXCLUDED.edge_process_epoch,carrier_session_id=EXCLUDED.carrier_session_id,desired='active'
 -- Every attach and tunnel sync reconciles; an assignment that already matches is left untouched.
 WHERE x.desired<>'active' OR x.edge_process_epoch<>EXCLUDED.edge_process_epoch OR x.carrier_session_id<>EXCLUDED.carrier_session_id
RETURNING x.route_id
), removed AS (
SELECT x.route_id,x.edge_node_id FROM endpoint_edge_assignments x JOIN endpoints e ON e.id=x.endpoint_id
WHERE e.agent_machine_id=$1 AND ($2='' OR e.id=$2) AND x.desired='active'
AND NOT EXISTS(SELECT 1 FROM desired d WHERE d.route_id=x.route_id AND d.edge_node_id=x.edge_node_id)
ORDER BY x.route_id,x.edge_node_id FOR NO KEY UPDATE OF x
)
UPDATE endpoint_edge_assignments x SET desired='removed',observed_ready=false
FROM removed r WHERE x.route_id=r.route_id AND x.edge_node_id=r.edge_node_id`, machineID, endpointID)
	return err
}
