package endpoints

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Execer is a pool or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// EdgesServeTx reports whether every given edge process serves tunnel routes on agent carriers.
func EdgesServeTx(ctx context.Context, tx *db.Tx, nodes, epochs []string) (bool, error) {
	if len(nodes) == 0 || len(nodes) != len(epochs) {
		return false, nil
	}
	var served int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM control_tunnel_nodes n JOIN unnest($1::text[],$2::text[]) AS e(node,epoch) ON n.id=e.node
AND n.endpoints_epoch=e.epoch AND n.tunnel_endpoints_epoch=e.epoch`, nodes, epochs).Scan(&served)
	return served == len(nodes), err
}

// RecordEdgeServes notes that this edge process admits endpoint routes (it pulled its runtime
// snapshot advertising the capability) and, with tunnels, tunnel routes on agent carriers.
func RecordEdgeServes(ctx context.Context, db Execer, nodeID, epoch string, tunnels bool) error {
	_, err := db.Exec(ctx, `UPDATE control_tunnel_nodes SET endpoints_epoch=$2,
tunnel_endpoints_epoch=CASE WHEN $3 THEN $2 ELSE tunnel_endpoints_epoch END
WHERE id=$1 AND process_epoch=$2 AND (endpoints_epoch IS DISTINCT FROM $2 OR $3 AND tunnel_endpoints_epoch IS DISTINCT FROM $2)`, nodeID, epoch, tunnels)
	return err
}

// ObserveTx records an edge's observation of one endpoint route. It reports false when the
// observation is not for a current endpoint assignment (for example one removed since the edge's
// last pull); such observations are dropped, never an error, so they cannot fail the observations
// of other routes in the same report.
//
// routeRevision, when not zero (a lasting tunnel's route, whose edge report carries it; leased routes and the agent's own pulls pass 0), is the revision of the route the edge observed: an observation of another revision
// (the edge still serves the route as it was before a change) is dropped, so a changed route counts as ready only
// once an edge serves the new revision.
//
// An unchanged observation is only read; that the edge still reports is its node's carriers_reported_at. stored reports
// whether the route now has the state the edge saw: a ready route whose carrier is not known ready yet does not.
func ObserveTx(ctx context.Context, tx *db.Tx, nodeID, epoch string, o runtimewire.Observation, routeRevision int64) (current, stored bool, err error) {
	// A route is ready on an edge only while the agent's carrier session there is ready too: after a
	// host restart an edge kept reporting its routes on a carrier that was gone (ready=false), and
	// DNS, health and private access kept sending traffic to that edge (Linux test VM test-s1, 2026-10-26).
	err = tx.QueryRow(ctx, `WITH assignment AS (
SELECT x.route_id,x.edge_node_id,x.observed_ready AS was,x.observed_ready,
 ($6 AND x.desired='active' AND EXISTS(SELECT 1 FROM runtime_carrier_attachments ra
  JOIN endpoints e ON e.id=x.endpoint_id AND e.agent_machine_id=ra.machine_id WHERE ra.edge_node_id=x.edge_node_id
  AND ra.edge_process_epoch=x.edge_process_epoch AND ra.session_id=x.carrier_session_id AND ra.ready)) AS want
FROM endpoint_edge_assignments x
WHERE x.route_id=$1 AND x.edge_node_id=$2 AND x.edge_process_epoch=$3 AND x.carrier_session_id=$4 AND x.generation=$5
 AND ($7::bigint=0 OR EXISTS(SELECT 1 FROM endpoint_routes er WHERE er.id=x.route_id AND er.revision=$7))
), written AS (
UPDATE endpoint_edge_assignments x SET observed_ready=a.want,observed_at=now()
FROM assignment a WHERE a.observed_ready IS DISTINCT FROM a.want
 AND x.route_id=a.route_id AND x.edge_node_id=a.edge_node_id
 AND x.edge_process_epoch=$3 AND x.carrier_session_id=$4 AND x.generation=$5
RETURNING x.route_id
), logged AS (
INSERT INTO tunnel_log_entries(id,account_id,tunnel_id,route_id,level,component,code,message,metadata,correlation_id,occurred_at)
SELECT 'log_edge_'||gen_random_uuid()::text,e.account_id,e.tunnel_id,r.tunnel_route_id,
 CASE WHEN a.want THEN 'info' ELSE 'warn' END,'edge',
 CASE WHEN a.want THEN 'tunnel_edge_ready' ELSE 'tunnel_edge_not_ready' END,
 CASE WHEN a.want THEN 'The edge is serving this route.' ELSE 'The edge is not serving this route.' END,
 '{}'::jsonb,$4,now()
FROM assignment a JOIN written w ON w.route_id=a.route_id JOIN endpoint_routes r ON r.id=a.route_id JOIN endpoints e ON e.id=r.endpoint_id
WHERE r.tunnel_route_id IS NOT NULL AND coalesce(a.was,false) IS DISTINCT FROM a.want
)
SELECT EXISTS(SELECT 1 FROM assignment),EXISTS(SELECT 1 FROM assignment WHERE want=$6)`,
		o.RouteID, nodeID, epoch, o.SessionID, int64(o.AttachmentGeneration), o.Ready, routeRevision).Scan(&current, &stored)
	return current, stored, err
}

const (
	// ChangeOverlap re-reads changes committed by transactions still open at the previous answer: a row's changed_at is
	// taken when it is written, not when it commits.
	ChangeOverlap = 10 * time.Second
	// changeWindow: an older cursor is answered with everything.
	changeWindow = 10 * time.Minute
)

// ChangedRoutes is which of an edge's tunnel routes changed since the cursor of an earlier answer, reading overlap further
// back, and the cursor for next time. everything means a new or old cursor, or more changes than limit.
func ChangedRoutes(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, nodeID, epoch, since string, overlap time.Duration, limit int) (cursor string, routes []string, everything bool, err error) {
	var now time.Time
	if err = q.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return "", nil, false, err
	}
	cursor = now.UTC().Format(time.RFC3339Nano)
	last, parseErr := time.Parse(time.RFC3339Nano, since)
	if parseErr != nil || now.Sub(last) >= changeWindow {
		return cursor, nil, true, nil
	}
	rows, err := q.Query(ctx, `SELECT route_id FROM endpoint_edge_assignments
WHERE edge_node_id=$1 AND edge_process_epoch=$2 AND changed_at>$3 ORDER BY route_id LIMIT $4`, nodeID, epoch, last.Add(-overlap), limit+1)
	if err != nil {
		return "", nil, false, err
	}
	if routes, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return "", nil, false, err
	}
	if len(routes) > limit {
		return cursor, nil, true, nil
	}
	return cursor, routes, false, nil
}
