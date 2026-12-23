package endpoints

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Execer is a pool or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RecordEdgeServes notes that this edge process admits endpoint routes (it pulled its runtime
// snapshot advertising the capability) and, with tunnels, tunnel routes on agent carriers.
func RecordEdgeServes(ctx context.Context, db Execer, nodeID, epoch string, tunnels bool) error {
	_, err := db.Exec(ctx, `UPDATE control_tunnel_nodes SET endpoints_epoch=$2,
tunnel_endpoints_epoch=CASE WHEN $3 THEN $2 ELSE tunnel_endpoints_epoch END
WHERE id=$1 AND process_epoch=$2 AND (endpoints_epoch IS DISTINCT FROM $2 OR $3 AND tunnel_endpoints_epoch IS DISTINCT FROM $2)`, nodeID, epoch, tunnels)
	return err
}

// EdgesServeTx reports whether every given edge process admits endpoint routes, and with tunnels,
// tunnel routes on agent carriers.
func EdgesServeTx(ctx context.Context, tx *db.Tx, nodes, epochs []string, tunnels bool) (bool, error) {
	if len(nodes) == 0 || len(nodes) != len(epochs) {
		return false, nil
	}
	var served int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM control_tunnel_nodes n JOIN unnest($1::text[],$2::text[]) AS e(node,epoch) ON n.id=e.node
AND n.endpoints_epoch=e.epoch AND (NOT $3 OR n.tunnel_endpoints_epoch=e.epoch)`, nodes, epochs, tunnels).Scan(&served)
	return served == len(nodes), err
}

// EdgeAdmissions returns the endpoint route admissions for one edge process: each live assignment
// whose agent runtime carrier on this edge is still valid becomes an admission bound to that
// carrier's identity, with the route's own id, hostname and kind. Callers send these only to an
// edge that advertised runtimewire.CapabilityEndpoints.
func EdgeAdmissions(ctx context.Context, q Querier, nodeID, epoch string, expiresAt time.Time) ([]runtimewire.Admission, error) {
	all := []runtimewire.Admission{}
	var after Position
	for {
		// A page of rows may end in rows that are not live admissions; Position is the last row either way.
		page, last, err := EdgeAdmissionsPage(ctx, q, nodeID, epoch, after, expiresAt, edgeAdmissionsPageRows-1)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if len(page) < edgeAdmissionsPageRows {
			return all, nil
		}
		after = last
	}
}

// edgeAdmissionsPageRows is how many rows one query of the full set reads.
const edgeAdmissionsPageRows = 500

// Position is a keyset position in an edge's endpoint assignments, ordered by carrier session and
// route id; the zero Position is before the first.
type Position struct{ Session, Route string }

// EdgeAdmissionsPage is EdgeAdmissions from after the given position, at most limit+1 rows (the
// extra row tells the caller there is more), with the position of the last row returned.
func EdgeAdmissionsPage(ctx context.Context, q Querier, nodeID, epoch string, after Position, expiresAt time.Time, limit int) ([]runtimewire.Admission, Position, error) {
	rows, err := q.Query(ctx, `SELECT x.carrier_session_id,x.route_id,a.admission,x.generation,r.hostname,r.revision,e.id,e.access_mode,true
FROM endpoint_edge_assignments x JOIN endpoint_routes r ON r.id=x.route_id JOIN endpoints e ON e.id=x.endpoint_id
JOIN runtime_carrier_attachments a ON a.machine_id=e.agent_machine_id AND a.edge_node_id=x.edge_node_id
 AND a.edge_process_epoch=x.edge_process_epoch AND a.session_id=x.carrier_session_id
 AND a.agent_capabilities @> ARRAY['endpoints']::text[]
WHERE x.edge_node_id=$1 AND x.edge_process_epoch=$2 AND x.desired='active' AND e.kind='preview' AND `+liveEndpoint+`
AND a.route_id IN (SELECT paperboat.runtime_carriers_valid($1,$2,false))
AND (x.carrier_session_id,x.route_id)>($4,$5)
ORDER BY x.carrier_session_id,x.route_id LIMIT $3`, nodeID, epoch, limit+1, after.Session, after.Route)
	if err != nil {
		return nil, Position{}, err
	}
	return scanEdgeAdmissions(rows, expiresAt)
}

// EdgeAdmissionsChanged returns the endpoint assignments of one edge process whose admission may
// have changed after since: each is an admission (as EdgeAdmissions would answer it) or a removed
// route id. Callers ask from a little before their last answer, so a change committed late is not
// missed; answering a row twice is harmless.
func EdgeAdmissionsChanged(ctx context.Context, q Querier, nodeID, epoch string, since time.Time, after Position, expiresAt time.Time, limit int) ([]runtimewire.Admission, []string, Position, error) {
	rows, err := q.Query(ctx, `SELECT x.carrier_session_id,x.route_id,a.admission,x.generation,r.hostname,r.revision,e.id,e.access_mode,
 coalesce(x.desired='active' AND a.route_id IS NOT NULL AND `+liveEndpoint+`
 AND paperboat.runtime_carrier_valid(a.route_id,a.edge_node_id,a.edge_process_epoch,false),false)
FROM endpoint_edge_assignments x JOIN endpoint_routes r ON r.id=x.route_id JOIN endpoints e ON e.id=x.endpoint_id
LEFT JOIN runtime_carrier_attachments a ON a.machine_id=e.agent_machine_id AND a.edge_node_id=x.edge_node_id
 AND a.edge_process_epoch=x.edge_process_epoch AND a.session_id=x.carrier_session_id
 AND a.agent_capabilities @> ARRAY['endpoints']::text[]
WHERE x.edge_node_id=$1 AND x.edge_process_epoch=$2 AND x.changed_at>$3 AND e.kind='preview'
AND (x.carrier_session_id,x.route_id)>($5,$6)
ORDER BY x.carrier_session_id,x.route_id LIMIT $4`, nodeID, epoch, since, limit+1, after.Session, after.Route)
	if err != nil {
		return nil, nil, Position{}, err
	}
	return scanEdgeAdmissionsWithRemovals(rows, expiresAt)
}

// scanEdgeAdmissions builds each row into its endpoint admission and returns the position of the
// last row.
func scanEdgeAdmissions(rows pgx.Rows, expiresAt time.Time) ([]runtimewire.Admission, Position, error) {
	admissions, _, last, err := scanEdgeAdmissionsWithRemovals(rows, expiresAt)
	return admissions, last, err
}

// scanEdgeAdmissionsWithRemovals builds each live row into its endpoint admission and returns the
// other rows' route ids as removed, with the position of the last row.
func scanEdgeAdmissionsWithRemovals(rows pgx.Rows, expiresAt time.Time) ([]runtimewire.Admission, []string, Position, error) {
	defer rows.Close()
	out, removed := []runtimewire.Admission{}, []string{}
	var last Position
	for rows.Next() {
		var raw []byte
		var session, route, hostname, endpoint, access string
		var generation, revision int64
		var live bool
		if err := rows.Scan(&session, &route, &raw, &generation, &hostname, &revision, &endpoint, &access, &live); err != nil {
			return nil, nil, Position{}, err
		}
		last = Position{Session: session, Route: route}
		if !live {
			removed = append(removed, route)
			continue
		}
		var a runtimewire.Admission
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, nil, Position{}, err
		}
		a.Binding.RouteID, a.Binding.RouteGeneration = route, uint64(revision)
		a.RouteRevision, a.AttachmentGeneration = uint64(revision), uint64(generation)
		a.Hostname, a.EndpointID, a.AccessMode = hostname, endpoint, access
		a.RouteKind = runtimewire.EndpointPublicRouteKind
		if access != "public" {
			a.RouteKind = runtimewire.EndpointRestrictedRouteKind
		}
		a.ExpiresAt = expiresAt
		out = append(out, a)
	}
	return out, removed, last, rows.Err()
}

// ObserveTx records an edge's observation of one endpoint route. It reports false when the
// observation is not for a current endpoint assignment (for example one removed since the edge's
// last pull); such observations are dropped, never an error, so they cannot fail the observations
// of other routes in the same report.
//
// routeRevision, when not zero (a tunnel route, whose edge report carries it; previews and the agent's own pulls pass 0), is the revision of the route the edge observed: an observation of another revision
// (the edge still serves the route as it was before a change) is dropped, so a changed route counts as ready only
// once an edge serves the new revision.
//
// Edges repeat every observation every few seconds; an unchanged one is written only to refresh observed_at
// once it is older than ObservationRefresh, otherwise it is only read.
func ObserveTx(ctx context.Context, tx *db.Tx, nodeID, epoch string, o runtimewire.Observation, routeRevision int64) (bool, error) {
	var current bool
	// A route is ready on an edge only while the agent's carrier session there is ready too: after a
	// host restart an edge kept reporting its routes on a carrier that was gone (ready=false), and
	// DNS, health and private access kept sending traffic to that edge (Linux test VM test-s1, 2026-10-26).
	err := tx.QueryRow(ctx, `WITH assignment AS (
SELECT x.route_id,x.edge_node_id,x.observed_ready AS was,x.observed_ready,x.observed_at,
 ($6 AND x.desired='active' AND EXISTS(SELECT 1 FROM runtime_carrier_attachments ra WHERE ra.edge_node_id=x.edge_node_id
  AND ra.edge_process_epoch=x.edge_process_epoch AND ra.session_id=x.carrier_session_id AND ra.ready)) AS want
FROM endpoint_edge_assignments x
WHERE x.route_id=$1 AND x.edge_node_id=$2 AND x.edge_process_epoch=$3 AND x.carrier_session_id=$4 AND x.generation=$5
 AND ($8::bigint=0 OR EXISTS(SELECT 1 FROM endpoint_routes er WHERE er.id=x.route_id AND er.revision=$8))
), written AS (
UPDATE endpoint_edge_assignments x SET observed_ready=a.want,observed_at=now()
FROM assignment a WHERE (a.observed_ready IS DISTINCT FROM a.want OR a.observed_at IS NULL OR a.observed_at<now()-$7::interval)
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
WHERE e.kind='tunnel' AND r.tunnel_route_id IS NOT NULL AND coalesce(a.was,false) IS DISTINCT FROM a.want
)
SELECT EXISTS(SELECT 1 FROM assignment)`,
		o.RouteID, nodeID, epoch, o.SessionID, int64(o.AttachmentGeneration), o.Ready, ObservationRefresh.String(), routeRevision).Scan(&current)
	return current, err
}

// ObservationRefresh is how stale an unchanged edge observation may get before it is written again; readers
// accept one up to 2 minutes old next to the edge's heartbeat and epoch (preview_routes, migration 188; tunnelv1
// health projection).
const ObservationRefresh = time.Minute

// TunnelsChangedAt is the newest change after since to a tunnel assignment of one edge process, or
// the zero time. The edge compares it with the last value it saw to pull its tunnel routes at once.
func TunnelsChangedAt(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, nodeID, epoch string, since time.Time) (time.Time, error) {
	var changed *time.Time
	err := q.QueryRow(ctx, `SELECT max(x.changed_at) FROM endpoint_edge_assignments x JOIN endpoints e ON e.id=x.endpoint_id
WHERE x.edge_node_id=$1 AND x.edge_process_epoch=$2 AND x.changed_at>$3 AND e.kind='tunnel'`, nodeID, epoch, since).Scan(&changed)
	if err != nil || changed == nil {
		return time.Time{}, err
	}
	return *changed, nil
}

// RemovalReasons names, for each route a pull answered as removed (EdgeAdmissionsChanged), the first
// condition that failed: the assignment and endpoint checks, then runtime_carrier_valid's (migration
// 486) in its order. Run only for removed rows, so a hot pull pays nothing while every row is live.
func RemovalReasons(ctx context.Context, q Querier, nodeID, epoch string, routeIDs []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `SELECT x.route_id, CASE
 WHEN x.desired<>'active' THEN 'assignment_removed'
 WHEN NOT (`+liveEndpoint+`) THEN 'endpoint_not_live'
 WHEN a.route_id IS NULL THEN 'carrier_session_gone'
 WHEN a.drain_until IS NOT NULL AND NOT (a.ready AND a.drain_until>now()) THEN 'move_drain_ended'
 WHEN NOT (a.ready OR a.expires_at>now()) THEN 'carrier_not_ready_expired'
 WHEN m.id IS NULL OR m.user_id<>a.account_id OR m.revoked_at IS NOT NULL OR m.deleted_at IS NOT NULL OR m.seat_state<>'occupied' THEN 'machine_not_active'
 WHEN m.installation_generation<>a.installation_generation OR m.worker_generation<a.worker_generation OR m.public_identity_key<>a.public_identity_key THEN 'machine_identity_changed'
 WHEN u.id IS NULL OR u.status<>'active' THEN 'account_not_active'
 WHEN r.id IS NULL OR r.environment_id<>m.environment_id OR r.desired_revision<>a.route_revision OR r.kind<>'runtime_https_wss'
  OR r.desired_state NOT IN ('attached','replacing') OR r.public_host<>r.managed_public_host THEN 'carrier_route_changed'
 WHEN env.id IS NULL OR env.desired_state<>'active' THEN 'environment_not_active'
 WHEN n.id IS NULL OR n.process_epoch<>a.edge_process_epoch OR NOT ((n.ready AND n.state='ready') OR (n.state='draining' AND n.drain_deadline>now()))
  OR (n.drain_deadline IS NOT NULL AND n.drain_deadline<=now()) THEN 'edge_not_ready'
 WHEN n.last_heartbeat_at<=now()-interval '30 seconds' OR n.registry_expires_at<=now() THEN 'edge_heartbeat_stale'
 WHEN NOT (n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]) THEN 'edge_capabilities'
 WHEN NOT (paperboat.node_edge_eligible_core(n.id,a.account_id,m.owner_team_id) OR paperboat.node_managed_edge_eligible(n.id,a.account_id,m.owner_team_id)) THEN 'edge_not_eligible'
 ELSE 'live_now' END
FROM endpoint_edge_assignments x JOIN endpoints e ON e.id=x.endpoint_id
LEFT JOIN runtime_carrier_attachments a ON a.machine_id=e.agent_machine_id AND a.edge_node_id=x.edge_node_id
 AND a.edge_process_epoch=x.edge_process_epoch AND a.session_id=x.carrier_session_id AND a.agent_capabilities @> ARRAY['endpoints']::text[]
LEFT JOIN user_machines m ON m.id=a.machine_id LEFT JOIN users u ON u.id=a.account_id
LEFT JOIN control_routes r ON r.id=a.route_id LEFT JOIN control_environments env ON env.id=r.environment_id
LEFT JOIN control_tunnel_nodes n ON n.id=a.edge_node_id
WHERE x.edge_node_id=$1 AND x.edge_process_epoch=$2 AND x.route_id=ANY($3)`, nodeID, epoch, routeIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string, len(routeIDs))
	for rows.Next() {
		var route, reason string
		if err := rows.Scan(&route, &reason); err != nil {
			return nil, err
		}
		out[route] = reason
	}
	return out, rows.Err()
}
