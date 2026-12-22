-- +goose Up
-- The three carrier checks of migrations 553 and 693, unchanged but for one condition: a ready carrier needs a report of
-- its edge within 2 minutes (734), not a write of its own row. An edge reports every carrier it was given each time, so
-- the two are the same moment.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.runtime_carrier_valid(wanted_route text, wanted_node text, wanted_epoch text, require_ready boolean)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
BEGIN
 RETURN (SELECT EXISTS (
 SELECT 1 FROM runtime_carrier_attachments a
 JOIN user_machines m ON m.id=a.machine_id
 JOIN control_routes r ON r.id=a.route_id
 JOIN control_environments e ON e.id=r.environment_id
 JOIN control_tunnel_nodes n ON n.id=a.edge_node_id
 JOIN users u ON u.id=a.account_id
 WHERE a.route_id=wanted_route AND a.edge_node_id=wanted_node AND a.edge_process_epoch=wanted_epoch
 AND (a.ready OR a.expires_at>now()) AND m.user_id=a.account_id AND u.status='active'
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND paperboat.node_serves_runtime_carrier(n.id,a.account_id,m.owner_team_id)
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 ));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.runtime_carrier_current(wanted_route text, require_ready boolean)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 SELECT EXISTS (
 SELECT 1 FROM runtime_carrier_attachments a
 JOIN user_machines m ON m.id=a.machine_id
 JOIN control_routes r ON r.id=a.route_id
 JOIN control_environments e ON e.id=r.environment_id
 JOIN control_tunnel_nodes n ON n.id=a.edge_node_id
 JOIN users u ON u.id=a.account_id
 WHERE a.route_id=wanted_route AND (a.ready OR a.expires_at>now())
 AND m.user_id=a.account_id AND u.status='active'
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND paperboat.node_serves_runtime_carrier(n.id,a.account_id,m.owner_team_id)
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 );
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.runtime_carriers_valid(wanted_node text, wanted_epoch text, require_ready boolean) RETURNS SETOF text
    LANGUAGE plpgsql STABLE ROWS 1000
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN QUERY WITH node AS MATERIALIZED (
  -- node_serves_runtime_carrier's conditions on the node itself, and whether it is a managed node in use
  SELECT n.allowed_account_ids, n.carriers_reported_at > now() - interval '2 minutes' AS reporting, NOT EXISTS(SELECT 1 FROM selfhost_installations i WHERE i.node_id = n.id AND i.scope_kind <> 'global')
    AND (ma.node_id IS NULL OR (ma.retired_at IS NULL AND region.enabled)) AS managed
  FROM control_tunnel_nodes n LEFT JOIN managed_node_authority ma ON ma.node_id = n.id LEFT JOIN operator_regions region ON region.id = ma.region_id
  WHERE n.id = wanted_node AND n.process_epoch = wanted_epoch
   AND ((n.ready AND n.state = 'ready') OR (n.state = 'draining' AND n.drain_deadline > now()))
   AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
   AND n.last_heartbeat_at > now() - interval '30 seconds' AND n.registry_expires_at > now()
   AND (n.drain_deadline IS NULL OR n.drain_deadline > now())
 ), held AS MATERIALIZED (
  SELECT a.* FROM runtime_carrier_attachments a CROSS JOIN node WHERE a.edge_node_id = wanted_node AND a.edge_process_epoch = wanted_epoch
   AND (a.ready OR a.expires_at > now()) AND (NOT require_ready OR (a.ready AND node.reporting))
 ), carrier AS MATERIALIZED (
  -- OFFSET 0 keeps the order: this edge's carriers, then one lookup by key for each. One kept plan serves an edge with
  -- ten carriers and one with thousands; left free, it started from every route of the product.
  SELECT a.route_id, a.account_id, m.owner_team_id
  FROM held a
  CROSS JOIN LATERAL (SELECT * FROM user_machines WHERE id = a.machine_id OFFSET 0) m
  CROSS JOIN LATERAL (SELECT * FROM control_routes WHERE id = a.route_id OFFSET 0) r
  CROSS JOIN LATERAL (SELECT * FROM control_environments WHERE id = r.environment_id OFFSET 0) e
  CROSS JOIN LATERAL (SELECT * FROM users WHERE id = a.account_id OFFSET 0) u
  WHERE m.user_id = a.account_id AND u.status = 'active'
   AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state = 'occupied'
   AND m.installation_generation = a.installation_generation AND m.worker_generation >= a.worker_generation
   AND m.public_identity_key = a.public_identity_key
   AND r.environment_id = m.environment_id AND r.desired_revision = a.route_revision
   AND r.kind = 'runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state = 'active'
   AND r.public_host = r.managed_public_host
 )
 -- node_managed_edge_eligible for a managed node; anything else asks the function, once per workspace
 SELECT unnest(w.routes) FROM (SELECT c.account_id, c.owner_team_id, array_agg(c.route_id) AS routes FROM carrier c GROUP BY c.account_id, c.owner_team_id) w CROSS JOIN node
 WHERE CASE WHEN node.managed AND (node.allowed_account_ids IS NULL OR w.account_id = ANY(node.allowed_account_ids))
    AND (w.owner_team_id IS NULL OR EXISTS(SELECT 1 FROM teams t WHERE t.team_id = w.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended)) THEN true
   ELSE node_serves_runtime_carrier(wanted_node, w.account_id, w.owner_team_id) END;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
