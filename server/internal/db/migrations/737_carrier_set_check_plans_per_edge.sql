-- +goose Up
-- The set check of migration 735 with the same conditions, planned for the edge that asks: an edge with thousands of
-- carriers reads each table once instead of four lookups per carrier, one with ten carriers still looks them up by key.
-- Edges ask every 5 seconds, so planning each time costs next to nothing.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.runtime_carriers_valid(wanted_node text, wanted_epoch text, require_ready boolean) RETURNS SETOF text
    LANGUAGE plpgsql STABLE ROWS 1000
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_custom_plan'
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
  -- named columns: a whole row carries its 2 KB admission, and 10,000 of them went through a temporary file
  SELECT a.route_id,a.account_id,a.machine_id,a.installation_generation,a.worker_generation,a.public_identity_key,a.route_revision
  FROM runtime_carrier_attachments a CROSS JOIN node WHERE a.edge_node_id = wanted_node AND a.edge_process_epoch = wanted_epoch
   AND (a.ready OR a.expires_at > now()) AND (NOT require_ready OR (a.ready AND node.reporting))
 ), joined AS (
  -- Joined by key alone, conditions after (OFFSET 0): with them inside, the planner expected one row and looked up each of
  -- 10,000 carriers in every table.
  SELECT a.*, m.owner_team_id, m.user_id, m.revoked_at, m.deleted_at, m.seat_state, m.environment_id AS machine_environment_id,
   m.installation_generation AS machine_installation, m.worker_generation AS machine_worker, m.public_identity_key AS machine_key,
   r.environment_id, r.desired_revision, r.kind, r.desired_state AS route_state, r.public_host, r.managed_public_host,
   e.desired_state AS environment_state, u.status
  FROM held a
  JOIN user_machines m ON m.id = a.machine_id
  JOIN control_routes r ON r.id = a.route_id
  JOIN control_environments e ON e.id = r.environment_id
  JOIN users u ON u.id = a.account_id
  OFFSET 0
 ), carrier AS MATERIALIZED (
  SELECT j.route_id, j.account_id, j.owner_team_id
  FROM joined j
  WHERE j.user_id = j.account_id AND j.status = 'active'
   AND j.revoked_at IS NULL AND j.deleted_at IS NULL AND j.seat_state = 'occupied'
   AND j.machine_installation = j.installation_generation AND j.machine_worker >= j.worker_generation
   AND j.machine_key = j.public_identity_key
   AND j.environment_id = j.machine_environment_id AND j.desired_revision = j.route_revision
   AND j.kind = 'runtime_https_wss' AND j.route_state IN ('attached','replacing') AND j.environment_state = 'active'
   AND j.public_host = j.managed_public_host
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
