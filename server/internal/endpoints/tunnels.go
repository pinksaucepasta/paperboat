package endpoints

import (
	"context"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// agentServesTunnels is the SQL predicate (parameter $1: the machine) for an agent whose tunnels
// ride on its runtime carriers: it holds at least one live carrier, and every live carrier
// advertises tunnel endpoints to an edge process that serves them. Until then the machine's
// tunnels keep their own connectors.
const agentServesTunnels = `EXISTS(SELECT 1 FROM runtime_carrier_attachments a WHERE a.machine_id=$1 AND a.drain_until IS NULL AND a.expires_at>now())
AND NOT EXISTS(SELECT 1 FROM runtime_carrier_attachments a LEFT JOIN control_tunnel_nodes n ON n.id=a.edge_node_id
 WHERE a.machine_id=$1 AND a.drain_until IS NULL AND a.expires_at>now() AND (NOT a.agent_capabilities @> ARRAY['endpoints','tunnel_endpoints']::text[]
 OR n.tunnel_endpoints_epoch IS DISTINCT FROM a.edge_process_epoch))`

// UnlapsedTunnel is the SQL predicate (over tunnels t) that leaves out a temporary tunnel whose lease ran out: the
// worker deletes that tunnel a little later, and nobody may open or count it meanwhile.
// It goes with t.deleted_at IS NULL: a lease that ended deleted its tunnel in the same statement (EndTunnelLeasesV1), and those rows
// are kept for 30 days, far more than the live ones.
const UnlapsedTunnel = `NOT EXISTS(SELECT 1 FROM paperboat.tunnel_leases tl WHERE tl.tunnel_id=t.id
 AND tl.end_reason IS NULL AND tl.lease_deadline<=now())`

// EndedTunnel is the SQL predicate (over tunnels t) for one that is over for good: deleted, past its end, its temporary lease
// run out, or its machine removed. Nothing about it changes any more, and nothing brings it back.
const EndedTunnel = `(t.desired_state='deleted' OR t.summary_code='expired' OR coalesce(t.expires_at<=now(),false) OR NOT ` + UnlapsedTunnel + `
 OR EXISTS(SELECT 1 FROM paperboat.user_machines gone WHERE gone.id=t.created_by_host_id AND (gone.revoked_at IS NOT NULL OR gone.deleted_at IS NOT NULL)))`

// engineTunnel is the SQL predicate (over tunnels t) for a live tunnel the engine can serve now:
// its routes are HTTP (any access; a restricted stream carries the edge's browser decision, which
// the agent re-checks), public TCP or TLS passthrough, or private TCP (opened only for an accessor
// grant the edge authorized). A tunnel moves as a whole.
const engineTunnel = liveTunnel + ` AND t.stable_endpoint LIKE 'https://_%' AND NOT EXISTS(SELECT 1 FROM tunnel_routes o
LEFT JOIN current_tunnel_route_viewer_policy v ON v.route_id=o.id
WHERE o.tunnel_id=t.id AND o.desired_state='active' AND o.deleted_at IS NULL
AND o.protocol<>'http' AND (o.protocol='private_tcp')=(coalesce(v.effective_access_mode,t.access_mode)='public'))`

// SyncAgentTunnelsTx makes the machine's tunnel endpoints match its tunnels: while its agent serves
// tunnels, every live tunnel it created is an endpoint with one endpoint route per active route;
// otherwise it has none, and its tunnels run on their connectors. Then it reconciles the agent's
// edge assignments.
func SyncAgentTunnelsTx(ctx context.Context, tx *db.Tx, machineID string) error {
	return syncAgentTunnelsTx(ctx, tx, machineID, "")
}

// SyncAgentTunnelTx is SyncAgentTunnelsTx for one tunnel (a create, pause, resume or route edit): the same statements,
// scoped to that tunnel, and the one-endpoint reconcile instead of the machine-wide one.
func SyncAgentTunnelTx(ctx context.Context, tx *db.Tx, machineID, tunnelID string) error {
	if tunnelID == "" {
		return ErrInvalid
	}
	return syncAgentTunnelsTx(ctx, tx, machineID, tunnelID)
}

func syncAgentTunnelsTx(ctx context.Context, tx *db.Tx, machineID, tunnelID string) error {
	reconcile := func() error {
		if tunnelID == "" {
			return ReconcileAgentTx(ctx, tx, machineID)
		}
		return ReconcileEndpointTx(ctx, tx, machineID, tunnelID)
	}
	var serves bool
	if err := tx.QueryRow(ctx, `SELECT `+agentServesTunnels, machineID).Scan(&serves); err != nil {
		return err
	}
	if !serves {
		if _, err := tx.Exec(ctx, `UPDATE endpoints SET desired_state='removed',updated_at=now() WHERE agent_machine_id=$1 AND ($2='' OR tunnel_id=$2) AND desired_state='active'`, machineID, tunnelID); err != nil {
			return err
		}
		return reconcile()
	}
	if _, err := tx.Exec(ctx, `UPDATE endpoints e SET desired_state='removed',updated_at=now() WHERE e.desired_state='active' AND e.agent_machine_id=$1
AND ($2='' OR e.tunnel_id=$2) AND NOT EXISTS(SELECT 1 FROM tunnels t WHERE t.id=e.tunnel_id AND t.created_by_host_id=$1 AND `+engineTunnel+`)`, machineID, tunnelID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO endpoints(id,kind,account_id,owner_team_id,agent_machine_id,access_mode,lifetime,tunnel_id)
SELECT t.id,'tunnel',t.account_id,t.owner_team_id,$1,t.access_mode,'persistent',t.id FROM tunnels t
WHERE t.created_by_host_id=$1 AND ($2='' OR t.id=$2) AND `+engineTunnel+`
ON CONFLICT(id) DO UPDATE SET access_mode=EXCLUDED.access_mode,owner_team_id=EXCLUDED.owner_team_id,desired_state='active',updated_at=now()
WHERE endpoints.desired_state<>'active' OR endpoints.access_mode IS DISTINCT FROM EXCLUDED.access_mode OR endpoints.owner_team_id IS DISTINCT FROM EXCLUDED.owner_team_id`, machineID, tunnelID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM endpoint_routes r USING endpoints e WHERE r.endpoint_id=e.id AND e.desired_state='active' AND e.agent_machine_id=$1 AND ($2='' OR e.tunnel_id=$2)
AND NOT EXISTS(SELECT 1 FROM tunnel_routes tr WHERE tr.id=r.tunnel_route_id AND tr.tunnel_id=e.tunnel_id AND tr.desired_state='active' AND tr.deleted_at IS NULL)`, machineID, tunnelID); err != nil {
		return err
	}
	// An engine tunnel has no connector to acknowledge its config: the agent serves the routes in
	// tunnel_routes, so the newest config generation is the active one (the DNS and status
	// projections read the active config).
	const newest = `SELECT max(h.generation) FROM tunnel_config_generations h WHERE h.tunnel_id=g.tunnel_id AND h.activation_state IN ('pending','active')`
	if _, err := tx.Exec(ctx, `UPDATE tunnel_config_generations g SET activation_state='superseded',activated_at=NULL
FROM endpoints e WHERE e.tunnel_id=g.tunnel_id AND e.desired_state='active' AND e.agent_machine_id=$1 AND ($2='' OR e.tunnel_id=$2)
AND g.activation_state='active' AND g.generation<>(`+newest+`)`, machineID, tunnelID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE tunnel_config_generations g SET activation_state='active',activated_at=now()
FROM endpoints e WHERE e.tunnel_id=g.tunnel_id AND e.desired_state='active' AND e.agent_machine_id=$1 AND ($2='' OR e.tunnel_id=$2)
AND g.activation_state='pending' AND g.generation=(`+newest+`)`, machineID, tunnelID); err != nil {
		return err
	}
	// The route's id is the tunnel route's id, so the edge, the agent and accounting name it the same
	// way on both paths; its revision follows the route generation.
	// A route whose revision or hostname changed is no longer observed ready by the edges holding it: each edge must
	// fetch the change and observe the new revision (ObserveTx drops observations of an older one) before the route
	// counts as ready; an address change waits for exactly that before it retires the old name. The assignment itself
	// keeps its generation, so the edge keeps admitting and serving the route while it stages the change.
	if _, err := tx.Exec(ctx, `WITH changed AS (
INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol,revision,tunnel_route_id)
SELECT tr.id,e.id,lower(CASE WHEN tr.match_type='managed' THEN tr.match_hostname ELSE substring(t.stable_endpoint from 9) END),tr.protocol,tr.generation,tr.id
FROM endpoints e JOIN tunnels t ON t.id=e.tunnel_id JOIN tunnel_routes tr ON tr.tunnel_id=t.id AND tr.desired_state='active' AND tr.deleted_at IS NULL
WHERE e.desired_state='active' AND e.agent_machine_id=$1 AND ($2='' OR e.tunnel_id=$2)
ON CONFLICT(id) DO UPDATE SET revision=EXCLUDED.revision,hostname=EXCLUDED.hostname WHERE endpoint_routes.revision<>EXCLUDED.revision OR endpoint_routes.hostname<>EXCLUDED.hostname
RETURNING id)
UPDATE endpoint_edge_assignments x SET observed_ready=false
FROM changed c WHERE x.route_id=c.id AND x.desired='active'`, machineID, tunnelID); err != nil {
		return err
	}
	return reconcile()
}

// tunnelAssignmentPrefix marks the edge assignment id of a tunnel route on the engine; the rest is
// the route id. It is what an edge reports back in its route observations.
const tunnelAssignmentPrefix = "epa_"

// IsTunnelAssignmentID reports whether an edge route assignment id names an engine tunnel route.
func IsTunnelAssignmentID(id string) bool { return strings.HasPrefix(id, tunnelAssignmentPrefix) }
