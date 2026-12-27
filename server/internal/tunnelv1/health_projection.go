package tunnelv1

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RefreshHealth is the package's RefreshHealth for one account's tunnels, now.
func (r *SQLRepository) RefreshHealth(ctx context.Context, accountID string, tunnelIDs []string) error {
	return RefreshHealth(ctx, r.db.Pool(), accountID, tunnelIDs, r.now().UTC())
}

type healthExecutor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// RefreshHealth projects current, exact edge-probed route readiness. A connected
// connector alone is insufficient, and a completed operation stays historical
// when a later outage makes the current health pending again. A route is ready
// when at least one live edge holding its active assignment has observed it ready
// (paperboat.endpoint_route_ready, shared with temporary tunnels), so one lagging edge does not
// make the route flap; that edge alone answers visitors wrongly until it converges. The expiry
// reconciler retains ownership of persisting expired summary/audit state.
func RefreshHealth(ctx context.Context, executor healthExecutor, accountID string, tunnelIDs []string, now time.Time) error {
	return refreshHealth(ctx, executor, []string{accountID}, tunnelIDs, now)
}

// refreshHealth is RefreshHealth for tunnels of several owners, in one statement: a team's list holds many.
func refreshHealth(ctx context.Context, executor healthExecutor, accountIDs, tunnelIDs []string, now time.Time) error {
	// The pending sweep fans out per account even for tunnels that no longer
	// exist; skip both projections outright instead of locking and recomputing
	// health for nothing (prod: 13,577 no-op calls / 314 s at idle).
	if len(tunnelIDs) == 0 {
		return nil
	}
	_, err := executor.Exec(ctx, `WITH locked AS MATERIALIZED (
 SELECT t.id,t.account_id,t.desired_state,t.expires_at FROM tunnels t
 WHERE t.account_id=ANY($1::text[]) AND t.id=ANY($2::text[]) ORDER BY t.id FOR NO KEY UPDATE OF t
 ), health AS (
 SELECT t.id,t.account_id,t.desired_state,CASE WHEN t.desired_state='deleted' THEN 'deleted'
 WHEN t.expires_at IS NOT NULL AND t.expires_at<=$3 THEN 'expired'
 WHEN t.desired_state='paused' THEN 'paused'
 WHEN EXISTS(SELECT 1 FROM tunnels own JOIN tunnel_routes sr ON sr.tunnel_id=own.id AND sr.desired_state='active' AND sr.deleted_at IS NULL AND sr.service_id IS NOT NULL
 WHERE own.id=t.id AND NOT paperboat.tunnel_service_stands(sr.service_id,own.account_id,own.created_by_host_id,sr.origin_address)
 AND NOT EXISTS(SELECT 1 FROM paperboat.machine_port_names n WHERE n.id=sr.service_id AND paperboat.tunnel_service_address(n.id,own.created_by_host_id,substring(sr.origin_address FROM ':([0-9]{1,5})$')::integer)<>sr.origin_address)) THEN 'service_unavailable'
 WHEN paperboat.workspace_edge_mode(t.account_id,paperboat.publication_workspace_team('tunnel',t.id))='self-hosted-only'
 AND EXISTS(SELECT 1 FROM tunnel_routes needed WHERE needed.tunnel_id=t.id AND needed.protocol IN('http','tls') AND needed.desired_state='active' AND needed.deleted_at IS NULL AND NOT EXISTS(SELECT 1 FROM tunnel_domains d WHERE d.route_id=needed.id AND d.account_id=t.account_id AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear')) THEN 'custom_domain_required'
 WHEN count(r.id)>0 AND bool_and(coalesce(probe.ready,false)) AND EXISTS(SELECT 1 FROM tunnel_route_origin_health oh JOIN tunnel_routes orr ON orr.id=oh.route_id
 WHERE oh.tunnel_id=t.id AND oh.state='unreachable' AND oh.observed_at>$3::timestamptz-($7::double precision*interval '1 second')
 AND orr.desired_state='active' AND orr.deleted_at IS NULL) THEN 'origin_unreachable'
 WHEN count(r.id)>0 AND bool_and(coalesce(probe.ready,false)) THEN 'ready'
 WHEN bool_or(coalesce(probe.failed,false)) THEN 'route_unavailable'
 ELSE 'pending' END AS code,
 -- Operations (what --wait polls) settle only once every live holder edge serves the route, so a
 -- visitor's first request on either edge of the pair is answered; the summary keeps any-holder.
 count(r.id)>0 AND bool_and(coalesce(probe.all_ready,false)) AS all_ready
 -- A route at a name the tunnel does not hold (its domain is not bound yet, or lapsed) is published nowhere, so no edge can
 -- ever report it ready: the tunnel is as healthy as its other routes.
 FROM locked t LEFT JOIN tunnel_routes r ON r.tunnel_id=t.id AND r.desired_state='active' AND r.deleted_at IS NULL
 AND EXISTS(SELECT 1 FROM tunnels own CROSS JOIN LATERAL paperboat.tunnel_has_name(own.id,COALESCE(r.match_hostname,'*.'||r.wildcard_suffix,substring(own.stable_endpoint from 9))) WHERE own.id=t.id)
 LEFT JOIN LATERAL (SELECT bool_and(paperboat.endpoint_route_ready(er.id,$3,false)) AS ready,
 bool_and(paperboat.endpoint_route_ready(er.id,$3,true)) AS all_ready, false AS failed
 FROM endpoint_routes er JOIN endpoints e ON e.id=er.endpoint_id AND e.tunnel_id=t.id AND e.desired_state='active'
 WHERE er.tunnel_route_id=r.id) probe ON true
 GROUP BY t.id,t.account_id,t.desired_state,t.expires_at
 ), updated AS (
 -- Edges report every few seconds; only a changed summary is written. Pending operations are settled from the
 -- projected health below, whether or not the summary changed.
 UPDATE tunnels t SET summary_code=h.code,summary_transitioned_at=$3
 FROM health h WHERE t.id=h.id AND h.code<>'expired' AND t.summary_code IS DISTINCT FROM h.code RETURNING t.id
 ), pending AS (
 SELECT o.id,t.code AS summary_code
 FROM operations o JOIN health t ON t.id=o.resource_id AND t.account_id=o.account_id WHERE o.account_id=ANY($1::text[]) AND o.resource_kind='tunnel'
 AND o.state IN ('pending','running') AND (
 ((t.code='expired' OR (t.code IN ('ready','origin_unreachable') AND t.all_ready)
 -- An address change is done when the old name stops serving: SettleAddressMoves drops the hold, the next probe settles it.
 AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_address_holds h WHERE h.tunnel_id=t.id AND h.kind='incoming' AND h.operation_id=o.id)) AND o.operation_type IN ('tunnel.create',$4::text,'tunnel.patch'))
 OR (t.desired_state IN ('paused','deleted') AND o.operation_type=CASE t.desired_state WHEN 'paused' THEN $5::text ELSE $6::text END
 AND NOT EXISTS (SELECT 1 FROM endpoint_edge_assignments x JOIN endpoints e ON e.id=x.endpoint_id WHERE e.tunnel_id=t.id AND x.desired='active')
 -- The edges have dropped the route: every live edge fetched a route snapshot that began after the change (the
 -- second absorbs the change's commit after the operation's own timestamp).
 AND NOT EXISTS (SELECT 1 FROM control_tunnel_nodes n WHERE n.state='ready' AND n.ready AND n.roles @> ARRAY['edge']::text[]
 AND n.tunnel_endpoints_epoch=n.process_epoch AND n.drain_deadline IS NULL AND n.last_heartbeat_at>$3::timestamptz-interval '15 seconds'
 AND (n.tunnel_snapshot_at IS NULL OR n.tunnel_snapshot_at<o.updated_at+interval '1 second')))
 )
 ORDER BY o.resource_id,o.id FOR NO KEY UPDATE OF o
 ), passthrough AS (
 -- A passthrough domain (no certificate) is added once every live edge holding its route serves the route and
 -- has fetched a route snapshot begun after the binding was written, so either edge of the pair answers it.
 -- shortcut: a passthrough add deleted before it completes stays running (no caller waits on it after delete).
 UPDATE operations o SET state='succeeded',phase='ready',progress=100,outcome='changed',
 result_reference=d.id,retrying=false,next_retry_at=NULL,error_code=NULL,completed_at=$3,updated_at=$3
 FROM tunnel_domains d JOIN tunnel_routes r ON r.id=d.route_id
 WHERE o.account_id=ANY($1::text[]) AND o.resource_id=d.id AND o.resource_kind='domain_binding' AND o.operation_type='domain.create' AND o.state IN ('pending','running')
 AND d.account_id=o.account_id AND d.tunnel_id=ANY($2::text[]) AND d.certificate_strategy='none' AND d.deleted_at IS NULL
 AND coalesce((SELECT bool_and(er.revision=r.generation AND paperboat.endpoint_route_ready(er.id,$3,true))
  FROM endpoint_routes er WHERE er.tunnel_route_id=r.id),false)
 AND d.conflict_state='clear' AND paperboat.workspace_domain_verified(d.workspace_domain_id)
 AND NOT EXISTS (SELECT 1 FROM control_tunnel_nodes n JOIN endpoint_edge_assignments x ON x.edge_node_id=n.id AND x.edge_process_epoch=n.process_epoch
  JOIN endpoint_routes er ON er.id=x.route_id AND er.tunnel_route_id=r.id WHERE x.desired='active'
  AND n.state='ready' AND n.ready AND n.roles @> ARRAY['edge']::text[]
  AND n.tunnel_endpoints_epoch=n.process_epoch AND n.drain_deadline IS NULL AND n.last_heartbeat_at>$3::timestamptz-interval '15 seconds'
  AND (n.tunnel_snapshot_at IS NULL OR n.tunnel_snapshot_at<o.updated_at+interval '1 second'))
 )
 UPDATE operations o SET state=CASE WHEN t.summary_code='expired' AND o.operation_type IN ('tunnel.create',$4::text,'tunnel.patch') THEN 'failed' ELSE 'succeeded' END,
 phase=CASE WHEN t.summary_code='expired' AND o.operation_type IN ('tunnel.create',$4::text,'tunnel.patch') THEN 'failed' ELSE 'ready' END,progress=100,retrying=false,next_retry_at=NULL,
 error_code=CASE WHEN t.summary_code='expired' AND o.operation_type IN ('tunnel.create',$4::text,'tunnel.patch') THEN 'tunnel_expired' ELSE NULL END,completed_at=$3,updated_at=$3
 FROM pending t WHERE o.id=t.id`, accountIDs, tunnelIDs, now, "tunnel."+stateOperationName(DesiredActive), "tunnel."+stateOperationName(DesiredPaused), "tunnel."+stateOperationName(DesiredDeleted), OriginHealthMaxAge.Seconds())
	return err
}

// RefreshPendingStateOperations settles the pause, deletion and passthrough domain operations still waiting for the
// edges. An edge calls it after each route snapshot fetch (that fetch is what completes them) and the certificate
// worker calls it every tick, so an add waiting through a long edge outage still completes once the edges serve it.
func RefreshPendingStateOperations(ctx context.Context, q interface {
	healthExecutor
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, now time.Time) error {
	// A passthrough add whose domain, route or tunnel went away can never be served: fail it with a clear code
	// instead of leaving `domain add --wait` running for good.
	if _, err := q.Exec(ctx, `UPDATE operations o SET state='failed',phase='failed',progress=100,retrying=false,next_retry_at=NULL,
 error_code=CASE WHEN t.expires_at<=$1 AND t.deleted_at IS NULL AND t.desired_state<>'deleted' AND d.deleted_at IS NULL
  AND r.deleted_at IS NULL AND r.desired_state<>'deleted' THEN 'tunnel_expired' ELSE 'domain_binding_removed' END,completed_at=$1,updated_at=$1
 FROM tunnel_domains d LEFT JOIN tunnel_routes r ON r.id=d.route_id LEFT JOIN tunnels t ON t.id=d.tunnel_id
 WHERE o.state IN ('pending','running') AND o.resource_kind='domain_binding' AND o.operation_type='domain.create'
 AND o.resource_id=d.id AND o.account_id=d.account_id AND d.certificate_strategy='none'
 AND (d.deleted_at IS NOT NULL OR r.id IS NULL OR r.deleted_at IS NOT NULL OR r.desired_state='deleted'
  OR t.id IS NULL OR t.deleted_at IS NOT NULL OR t.desired_state='deleted' OR t.expires_at<=$1)`, now); err != nil {
		return err
	}
	// A route.create/patch whose route can never be served (row gone, soft-deleted,
	// or tunnel gone) and a route.delete whose route row is gone
	// entirely stay running forever: nothing re-reads them (they settle only on
	// poll) and retention never deletes an unfinished operation. Fail the
	// bounded oldest batch each tick. A route.delete on a merely soft-deleted
	// route is left alone: the drain projection still owns it.
	if _, err := q.Exec(ctx, `UPDATE paperboat.operations o SET state='failed',phase='failed',progress=100,
 retrying=false,next_retry_at=NULL,error_code='route_gone',outcome='unchanged',completed_at=$1,updated_at=$1
 WHERE o.id IN (SELECT o2.id FROM paperboat.operations o2
 WHERE o2.state IN ('pending','running','uncertain') AND o2.resource_kind='route' AND o2.resource_id IS NOT NULL
 AND ((o2.operation_type IN ('route.create','route.patch')
 AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
 WHERE r.id=o2.resource_id AND t.account_id=o2.account_id AND r.deleted_at IS NULL))
 OR (o2.operation_type='route.delete'
 AND NOT EXISTS (SELECT 1 FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id
 WHERE r.id=o2.resource_id AND t.account_id=o2.account_id)))
 ORDER BY o2.updated_at LIMIT 100 FOR UPDATE SKIP LOCKED)`, now); err != nil {
		return err
	}
	// A tunnel operation whose tunnel row is gone (retention hard-delete after
	// desired_state=deleted, or a seed/test row) can never settle through
	// health: the projection joins the missing row away, and the fan-out below
	// now skips it instead of settling it. Fail the bounded oldest batch.
	if _, err := q.Exec(ctx, `UPDATE paperboat.operations o SET state='failed',phase='failed',progress=100,
 retrying=false,next_retry_at=NULL,error_code='tunnel_gone',outcome='unchanged',completed_at=$1,updated_at=$1
 WHERE o.id IN (SELECT o2.id FROM paperboat.operations o2
 WHERE o2.state IN ('pending','running','uncertain')
 AND o2.resource_kind='tunnel' AND o2.resource_id IS NOT NULL
 AND NOT EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE t.id=o2.resource_id AND t.account_id=o2.account_id)
 ORDER BY o2.updated_at LIMIT 100 FOR UPDATE SKIP LOCKED)`, now); err != nil {
		return err
	}
	// Three batches, so none can fill another's (passthrough adds are projected through their tunnel, RefreshHealth):
	// tunnel state operations; passthrough adds of the last 15 minutes, so a new add always gets in even when older
	// ones wait (paused tunnel, offline connector); and older adds only once they can complete now (live tunnel,
	// verified clear domain, every edge serving the route), so an add that outlived a long edge outage completes
	// and adds that cannot finish yet never occupy a batch.
	rows, err := q.Query(ctx, `(SELECT o.account_id, o.resource_id AS tunnel FROM operations o
 WHERE o.state IN ('pending','running') AND o.resource_kind='tunnel' AND o.operation_type IN ($1,$2) AND o.resource_id IS NOT NULL
 -- An op for a tunnel that is gone can never settle through health (its locked
 -- set is empty); without this the same rows fan out to RefreshHealth every tick.
 AND EXISTS (SELECT 1 FROM tunnels t WHERE t.id = o.resource_id AND t.account_id = o.account_id)
 ORDER BY o.updated_at LIMIT 100)
 UNION ALL (SELECT o.account_id, d.tunnel_id FROM operations o JOIN tunnel_domains d ON d.id=o.resource_id AND d.account_id=o.account_id
 WHERE o.state IN ('pending','running') AND o.resource_kind='domain_binding' AND o.operation_type='domain.create' AND d.certificate_strategy='none' AND d.deleted_at IS NULL
 AND o.updated_at>$3::timestamptz-interval '15 minutes'
 ORDER BY o.updated_at LIMIT 100)
 UNION ALL (SELECT o.account_id, d.tunnel_id FROM operations o JOIN tunnel_domains d ON d.id=o.resource_id AND d.account_id=o.account_id
 JOIN tunnels t ON t.id=d.tunnel_id JOIN tunnel_routes r ON r.id=d.route_id
 WHERE o.state IN ('pending','running') AND o.resource_kind='domain_binding' AND o.operation_type='domain.create' AND d.certificate_strategy='none' AND d.deleted_at IS NULL
 AND o.updated_at<=$3::timestamptz-interval '15 minutes' AND t.desired_state='active' AND t.deleted_at IS NULL
 AND d.conflict_state='clear' AND paperboat.workspace_domain_verified(d.workspace_domain_id)
 AND coalesce((SELECT bool_and(er.revision=r.generation AND paperboat.endpoint_route_ready(er.id,$3,true))
  FROM endpoint_routes er WHERE er.tunnel_route_id=r.id),false)
 ORDER BY o.updated_at LIMIT 100)`,
		"tunnel."+stateOperationName(DesiredPaused), "tunnel."+stateOperationName(DesiredDeleted), now)
	if err != nil {
		return err
	}
	byAccount := map[string][]string{}
	for rows.Next() {
		var account, tunnel string
		if err := rows.Scan(&account, &tunnel); err != nil {
			rows.Close()
			return err
		}
		byAccount[account] = append(byAccount[account], tunnel)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// One account that keeps failing must not stop the others from settling.
	var errs []error
	for account, tunnels := range byAccount {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := RefreshHealth(ctx, q, account, tunnels, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
