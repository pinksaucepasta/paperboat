-- +goose Up
-- An edge asks every few seconds which of its carriers are valid, and a relay asks every second which of its members
-- are still eligible. Both ran a function per machine, about 0.2 ms with a warm plan: 2,000 machines cost each poll
-- 0.4 s. These answer the whole set in one statement by the same rules; the scalar functions stay the definition
-- for one row, and a node or workspace that is not on the managed pool is still decided by them.
SET LOCAL lock_timeout = '5s';

-- The routes of the edge process whose carrier runtime_carrier_valid(route, wanted_node, wanted_epoch, require_ready)
-- accepts.
-- +goose StatementBegin
CREATE FUNCTION paperboat.runtime_carriers_valid(wanted_node text, wanted_epoch text, require_ready boolean) RETURNS SETOF text
    LANGUAGE plpgsql STABLE ROWS 1000
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN QUERY WITH node AS MATERIALIZED (
  -- node_serves_runtime_carrier's conditions on the node itself, and whether it is a managed node in use
  SELECT n.allowed_account_ids, NOT EXISTS(SELECT 1 FROM selfhost_installations i WHERE i.node_id = n.id AND i.scope_kind <> 'global')
    AND (ma.node_id IS NULL OR (ma.retired_at IS NULL AND region.enabled)) AS managed
  FROM control_tunnel_nodes n LEFT JOIN managed_node_authority ma ON ma.node_id = n.id LEFT JOIN operator_regions region ON region.id = ma.region_id
  WHERE n.id = wanted_node AND n.process_epoch = wanted_epoch
   AND ((n.ready AND n.state = 'ready') OR (n.state = 'draining' AND n.drain_deadline > now()))
   AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
   AND n.last_heartbeat_at > now() - interval '30 seconds' AND n.registry_expires_at > now()
   AND (n.drain_deadline IS NULL OR n.drain_deadline > now())
 ), held AS MATERIALIZED (
  SELECT * FROM runtime_carrier_attachments a WHERE a.edge_node_id = wanted_node AND a.edge_process_epoch = wanted_epoch AND EXISTS(SELECT 1 FROM node)
   AND (a.ready OR a.expires_at > now()) AND (NOT require_ready OR (a.ready AND a.observed_at > now() - interval '2 minutes'))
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

-- Those of accounts for which node_pool_eligible(wanted_node, account, 'relay') holds.
-- +goose StatementBegin
CREATE FUNCTION paperboat.relay_eligible_accounts(wanted_node text, accounts text[]) RETURNS SETOF text
    LANGUAGE plpgsql STABLE ROWS 1000
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
BEGIN
 RETURN QUERY WITH node AS MATERIALIZED (
  SELECT n.allowed_account_ids, (i.id IS NULL OR (i.scope_kind = 'global' AND i.state = 'active' AND i.claim_complete AND octet_length(n.tls_spki_sha256) = 32))
    AND (ma.node_id IS NULL OR (ma.retired_at IS NULL AND region.enabled)) AS managed
  FROM control_tunnel_nodes n LEFT JOIN selfhost_installations i ON i.node_id = n.id
  LEFT JOIN managed_node_authority ma ON ma.node_id = n.id LEFT JOIN operator_regions region ON region.id = ma.region_id
  WHERE n.id = wanted_node
 )
 SELECT a.account FROM (SELECT DISTINCT x AS account FROM unnest(accounts) x) a
 LEFT JOIN selfhost_pool_policies p ON p.scope_kind = 'account' AND p.scope_id = a.account AND p.capability = 'relay'
 WHERE CASE WHEN coalesce(p.mode, 'mixed') = 'mixed' AND EXISTS(SELECT 1 FROM node WHERE node.managed
   AND (node.allowed_account_ids IS NULL OR a.account = ANY(node.allowed_account_ids))) THEN true
  ELSE node_pool_eligible(wanted_node, a.account, 'relay') END;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
