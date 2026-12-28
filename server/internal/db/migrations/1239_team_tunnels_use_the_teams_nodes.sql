-- +goose Up
-- The workspace a tunnel was made in decides its nodes, not the machine it runs on: a personal machine that runs a team's tunnel also holds
-- carriers to the team's nodes. Which tunnels ride on such a carrier is decided per tunnel, by the tunnel's own workspace
-- (node_route_eligible, endpoints.reconcileTx).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);

-- The teams wanted_machine runs a tunnel for now, apart from the team it belongs to: those whose first such tunnel is oldest, and at most
-- shared/runtimeattachment MaximumTunnelTeams. It is empty at once when the machine, its owner or the team loses the right to the tunnel.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_tunnel_teams_v1(wanted_machine text) RETURNS TABLE(team_id text) LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT t.owner_team_id FROM user_machines m
 JOIN tunnels t ON t.created_by_host_id=m.id AND t.account_id=m.user_id AND t.owner_team_id IS NOT NULL AND t.owner_team_id IS DISTINCT FROM m.owner_team_id
 WHERE m.id=wanted_machine AND t.deleted_at IS NULL AND t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now())
  AND NOT EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=t.id AND (l.end_reason IS NOT NULL OR l.lease_deadline<=now()))
  AND team_paid_entitled(t.owner_team_id) AND workspace_tunnel_stands(t.account_id,t.owner_team_id,t.id)
 GROUP BY t.owner_team_id ORDER BY min(t.created_at),t.owner_team_id LIMIT 6;
END $$;
-- +goose StatementEnd

-- Whether wanted_node may hold a carrier of the machine because it is a node of a team the machine runs a tunnel for.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_team_carrier_v1(wanted_machine text, wanted_account text, wanted_node text) RETURNS boolean LANGUAGE plpgsql STABLE
 SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 RETURN EXISTS(SELECT 1 FROM paperboat.machine_tunnel_teams_v1(wanted_machine) t WHERE paperboat.node_serves_runtime_carrier(wanted_node,wanted_account,t.team_id));
END $$;
-- +goose StatementEnd

-- Migration 745's and 812's, with the teams' nodes.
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
 AND (a.ready OR a.expires_at>now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now())) AND m.user_id=a.account_id AND u.status='active'
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND (paperboat.node_serves_runtime_carrier(n.id,a.account_id,m.owner_team_id) OR paperboat.machine_team_carrier_v1(m.id,a.account_id,n.id))
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 ));
END
$function$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.runtime_carrier_current(wanted_route text, require_ready boolean)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN EXISTS (
 SELECT 1 FROM runtime_carrier_attachments a
 JOIN user_machines m ON m.id=a.machine_id
 JOIN control_routes r ON r.id=a.route_id
 JOIN control_environments e ON e.id=r.environment_id
 JOIN control_tunnel_nodes n ON n.id=a.edge_node_id
 JOIN users u ON u.id=a.account_id
 WHERE a.route_id=wanted_route AND (a.ready OR a.expires_at>now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now()))
 AND m.user_id=a.account_id AND u.status='active'
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND (paperboat.node_serves_runtime_carrier(n.id,a.account_id,m.owner_team_id) OR paperboat.machine_team_carrier_v1(m.id,a.account_id,n.id))
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 );
END
$function$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.runtime_carriers_valid(wanted_node text, wanted_epoch text, require_ready boolean, wanted_machines text[]) RETURNS SETOF text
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
   AND (a.ready OR a.expires_at > now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now())) AND (NOT require_ready OR (a.ready AND node.reporting))
   AND (wanted_machines IS NULL OR a.machine_id = ANY(wanted_machines))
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
  SELECT j.route_id, j.machine_id, j.account_id, j.owner_team_id
  FROM joined j
  WHERE j.user_id = j.account_id AND j.status = 'active'
   AND j.revoked_at IS NULL AND j.deleted_at IS NULL AND j.seat_state = 'occupied'
   AND j.machine_installation = j.installation_generation AND j.machine_worker >= j.worker_generation
   AND j.machine_key = j.public_identity_key
   AND j.environment_id = j.machine_environment_id AND j.desired_revision = j.route_revision
   AND j.kind = 'runtime_https_wss' AND j.route_state IN ('attached','replacing') AND j.environment_state = 'active'
   AND j.public_host = j.managed_public_host
 )
 -- node_managed_edge_eligible for a managed node; anything else asks the function, once per workspace, and then for each machine whether
 -- the node is of a team it runs a tunnel for
 SELECT x.route FROM (SELECT c.account_id, c.owner_team_id, array_agg(c.route_id) AS routes, array_agg(c.machine_id) AS machines
   FROM carrier c GROUP BY c.account_id, c.owner_team_id) w CROSS JOIN node
 CROSS JOIN LATERAL (SELECT CASE WHEN node.managed AND (node.allowed_account_ids IS NULL OR w.account_id = ANY(node.allowed_account_ids))
    AND (w.owner_team_id IS NULL OR EXISTS(SELECT 1 FROM teams t WHERE t.team_id = w.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended)) THEN true
   ELSE node_serves_runtime_carrier(wanted_node, w.account_id, w.owner_team_id) END AS serves OFFSET 0) own
 CROSS JOIN LATERAL unnest(w.routes, w.machines) x(route, machine)
 WHERE own.serves OR machine_team_carrier_v1(x.machine, w.account_id, wanted_node);
END
$$;
-- +goose StatementEnd

-- Migration 1233's, and a personal machine also stays on the relays of the teams it is shared with: their logins meet it there
-- (peersessions.meetOnTeamRelays). Taken out of the team, it loses them within a second.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.relay_eligible_subjects_v1(wanted_node text, accounts text[], endpoints text[]) RETURNS TABLE(account_id text, endpoint_id text)
    LANGUAGE plpgsql STABLE ROWS 1000
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH node AS MATERIALIZED (
  SELECT n.allowed_account_ids, (i.id IS NULL OR (i.scope_kind = 'global' AND i.state = 'active' AND i.claim_complete AND octet_length(n.tls_spki_sha256) = 32))
    AND (ma.node_id IS NULL OR (ma.retired_at IS NULL AND region.enabled)) AS managed
  FROM control_tunnel_nodes n LEFT JOIN selfhost_installations i ON i.node_id = n.id
  LEFT JOIN managed_node_authority ma ON ma.node_id = n.id LEFT JOIN operator_regions region ON region.id = ma.region_id
  WHERE n.id = wanted_node
 ), subject AS MATERIALIZED (
  SELECT x.account, x.endpoint, m.id IS NOT NULL AS machine, coalesce(m.owner_team_id, '') AS team
  FROM unnest(accounts, endpoints) x(account, endpoint) LEFT JOIN user_machines m ON m.id = x.endpoint AND m.user_id = x.account
 ), eligible AS MATERIALIZED (
  SELECT w.account, w.machine, w.team FROM (SELECT DISTINCT s.account, s.machine, s.team FROM subject s) w
  LEFT JOIN selfhost_pool_policies p ON p.scope_kind = 'account' AND p.scope_id = w.account AND p.capability = 'relay'
  WHERE CASE WHEN (w.team <> '' OR coalesce(p.mode, 'mixed') <> 'self-hosted-only') AND EXISTS(SELECT 1 FROM node WHERE node.managed
     AND (node.allowed_account_ids IS NULL OR w.account = ANY(node.allowed_account_ids))) THEN true
    WHEN w.machine THEN relay_workspace_eligible_v1(wanted_node, w.account, nullif(w.team, ''))
    ELSE node_pool_eligible(wanted_node, w.account, 'relay') END
 )
 SELECT s.account, s.endpoint FROM subject s WHERE EXISTS(SELECT 1 FROM eligible e WHERE e.account = s.account AND e.machine = s.machine AND e.team = s.team)
  OR (s.machine AND s.team = '' AND EXISTS(SELECT 1 FROM team_resource_bindings b JOIN teams t ON t.team_id = b.team_id AND t.deleted_at IS NULL AND NOT t.suspended
   JOIN team_members member ON member.team_id = b.team_id AND member.account_id = b.owner_account AND member.active
   WHERE b.resource_kind = 'machine' AND b.resource_id = s.endpoint AND b.active AND b.owner_account = s.account AND team_paid_entitled(b.team_id)
    AND relay_workspace_eligible_v1(wanted_node, s.account, b.team_id)));
END
$$;
-- +goose StatementEnd

-- What machine_tunnel_teams_v1 reads is notified too (migration 785): a machine taken out of a team, or whose last tunnel of the team ends,
-- loses its carriers to the team's nodes at the edge's next pull.
CREATE TRIGGER team_resource_bindings_notify_carriers AFTER UPDATE ON paperboat.team_resource_bindings FOR EACH ROW
 WHEN (OLD.resource_kind='machine' AND OLD.active IS DISTINCT FROM NEW.active) EXECUTE FUNCTION paperboat.notify_all_carriers();
-- Once per delete, not per row (migration 416): a team's delete takes all its bindings at once.
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_deleted_binding_carriers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS(SELECT 1 FROM deleted WHERE resource_kind='machine') THEN
  PERFORM pg_notify('machine_events', 'carrier:*');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_resource_bindings_notify_carriers_delete AFTER DELETE ON paperboat.team_resource_bindings
 REFERENCING OLD TABLE AS deleted FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_deleted_binding_carriers();
-- +goose StatementBegin
CREATE FUNCTION paperboat.notify_team_tunnel_carriers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_notify('machine_events', 'carrier:' || a.route_id) FROM paperboat.tunnels t JOIN paperboat.runtime_carrier_attachments a ON a.machine_id = t.created_by_host_id
   WHERE t.id = CASE WHEN TG_TABLE_NAME = 'tunnels' THEN to_jsonb(NEW)->>'id' ELSE to_jsonb(NEW)->>'tunnel_id' END AND t.owner_team_id IS NOT NULL;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER tunnels_notify_carriers AFTER UPDATE OF deleted_at, desired_state ON paperboat.tunnels FOR EACH ROW
 WHEN (NEW.owner_team_id IS NOT NULL AND (OLD.deleted_at, OLD.desired_state) IS DISTINCT FROM (NEW.deleted_at, NEW.desired_state)) EXECUTE FUNCTION paperboat.notify_team_tunnel_carriers();
CREATE TRIGGER tunnel_leases_notify_carriers AFTER UPDATE OF end_reason ON paperboat.tunnel_leases FOR EACH ROW
 WHEN (OLD.end_reason IS DISTINCT FROM NEW.end_reason) EXECUTE FUNCTION paperboat.notify_team_tunnel_carriers();
CREATE TRIGGER billing_workspaces_notify_carriers AFTER UPDATE OF state, period_start, period_end, renewal_grace_until ON paperboat.billing_workspaces FOR EACH ROW
 WHEN (NEW.team_id IS NOT NULL AND (OLD.state, OLD.period_start, OLD.period_end, OLD.renewal_grace_until) IS DISTINCT FROM (NEW.state, NEW.period_start, NEW.period_end, NEW.renewal_grace_until)) EXECUTE FUNCTION paperboat.notify_all_carriers();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
