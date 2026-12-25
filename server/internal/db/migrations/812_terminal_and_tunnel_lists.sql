-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- The terminal list asks which terminals are open to an email or a team. Every terminal has a policy row, nearly all of them
-- the owner's alone, and without these indexes each list read them all.
-- A CONCURRENTLY build that was interrupted leaves an invalid index of this name; drop it first.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_emails;
CREATE INDEX CONCURRENTLY terminal_browser_access_policies_emails
  ON paperboat.terminal_browser_access_policies USING gin (allowed_emails) WHERE audience='specific_emails';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_team;
CREATE INDEX CONCURRENTLY terminal_browser_access_policies_team
  ON paperboat.terminal_browser_access_policies (team_id) WHERE audience='team';
-- 768's function. Most accounts have no tunnel, and pb and the console ask for the list all the same: the plan of the whole
-- decision was made each time to answer with nothing (799 did this for previews).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.manageable_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, owner text,
    machine text, after_created_at timestamptz, after_id text, row_limit integer) RETURNS SETOF text
LANGUAGE plpgsql STABLE SET search_path TO 'paperboat','pg_catalog' SET plan_cache_mode TO 'force_custom_plan' AS $$
#variable_conflict use_column
BEGIN
 -- Without a team only the account's own machines count (hosts below): no tunnel on one of them, no list.
 IF NOT EXISTS(SELECT 1 FROM team_members AS tm WHERE tm.account_id = actor AND tm.active)
  AND NOT EXISTS(SELECT 1 FROM user_machines AS m JOIN tunnels AS t ON t.created_by_host_id = m.id WHERE m.user_id = actor) THEN
  RETURN;
 END IF;
 RETURN QUERY
 WITH rules AS (
   -- The allow rules for tunnel_manage in the account's teams whose subject may be the account (any role: a superset).
   SELECT tm.team_id, r.policy_id, r.target_kind, r.target_id FROM team_members AS tm
   JOIN workspace_policies AS p ON p.team_id = tm.team_id
   JOIN workspace_policy_rules AS r ON r.policy_id = p.id AND r.action = 'tunnel_manage' AND NOT r.deny
   WHERE tm.account_id = actor AND tm.active
     AND (r.subject_kind IN ('all', 'role') OR (r.subject_kind = 'account' AND r.subject_id = actor)
       OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups AS g
         WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), targets AS (
   SELECT r.team_id, r.target_id AS machine_id FROM rules AS r WHERE r.target_kind = 'machine'
   UNION
   SELECT r.team_id, tg.machine_id FROM rules AS r
   JOIN workspace_policy_tags AS tg ON tg.policy_id = r.policy_id AND tg.tag = r.target_id WHERE r.target_kind = 'tag'
 ), hosts AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT t.* FROM tunnels AS t
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    AND (t.account_id = actor OR t.access_mode IN ('private', 'team'))
    AND (q='' OR position(lower(q) in lower(t.id||' '||t.name||' '||t.stable_endpoint||' '||t.created_by_host_id))>0)
    AND CASE state
      WHEN '' THEN t.desired_state<>'deleted'
      WHEN 'live' THEN t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now())
      WHEN 'expired' THEN t.desired_state='active' AND t.expires_at<=now()
      ELSE t.desired_state=state END
    AND (owner='' OR (owner='mine' AND t.account_id=actor) OR (owner='shared' AND t.account_id<>actor) OR t.account_id=owner)
    AND (machine='' OR t.created_by_host_id=machine)
    AND (after_created_at IS NULL OR (t.created_at, t.id) < (after_created_at, after_id))
 ), used AS MATERIALIZED (
  SELECT m.* FROM user_machines AS m WHERE m.deleted_at IS NULL AND m.id IN (SELECT t.created_by_host_id FROM candidates AS t)
 ), host_rights AS MATERIALIZED (
  SELECT m.id, machine_capability_allowed(actor, m.id, 'tunnel_manage') AS manage FROM used AS m
 ), team_rights AS MATERIALIZED (
  SELECT m.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, m.id, 'tunnel_manage') AS manage
  FROM used AS m CROSS JOIN (SELECT c.owner_team_id AS team_id FROM candidates AS c WHERE c.owner_team_id IS NOT NULL
   UNION SELECT workspace_team WHERE workspace_team IS NOT NULL) AS t
 )
 -- Newest first, decided one row at a time until the page is full (OFFSET 0 keeps the order below the filter);
 -- the permission checks run only for the rows that get that far.
 SELECT x.id FROM (
  SELECT t.id, t.account_id, t.owner_team_id, t.access_mode, t.deleted_at IS NOT NULL AS deleted, m.id AS host_id,
   m.user_id AS host_user, m.owner_team_id AS host_team, m.configured_capabilities AS host_capabilities,
   h.manage AS host_manage, own.manage AS own_team_manage, ws.manage AS ws_team_manage
  FROM candidates AS t JOIN used AS m ON m.id = t.created_by_host_id
   LEFT JOIN host_rights AS h ON h.id = m.id
   LEFT JOIN team_rights AS own ON own.id = m.id AND own.team_id = t.owner_team_id
   LEFT JOIN team_rights AS ws ON ws.id = m.id AND ws.team_id = workspace_team
  ORDER BY t.created_at DESC, t.id DESC OFFSET 0
 ) AS x
 WHERE tunnel_management_decision(actor, x.id, x.account_id, x.owner_team_id, x.access_mode, x.deleted, x.host_user,
   x.host_team, x.host_capabilities, x.own_team_manage, x.host_manage)
  AND (NOT workspace_set OR workspace_tunnel_management_decision(actor, workspace_team, x.id, x.account_id, x.owner_team_id,
   x.access_mode, x.host_user, x.host_team, x.host_capabilities, x.ws_team_manage))
 LIMIT row_limit;
END;
$$;
-- +goose StatementEnd
-- 745's function with its plan kept, like runtime_carrier_valid beside it: finding a machine's pending terminal operations
-- planned this join of six tables on every call, the second largest load of a busy hour.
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
 AND n.process_epoch=a.edge_process_epoch AND paperboat.node_serves_runtime_carrier(n.id,a.account_id,m.owner_team_id)
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 );
END
$function$;
-- +goose StatementEnd
-- 745's function for some machines only. An edge asks for its lasting tunnels whenever one changes, and each time every
-- carrier on it was checked, 13,000 with 20,000 machines, to serve a few hundred tunnels.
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.runtime_carriers_valid(wanted_node text, wanted_epoch text, require_ready boolean) RETURNS SETOF text
    LANGUAGE sql STABLE ROWS 1000
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$ SELECT runtime_carriers_valid(wanted_node, wanted_epoch, require_ready, NULL) $$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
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
   AND (a.ready OR a.expires_at > now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now())) AND (NOT require_ready OR (a.ready AND node.reporting))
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
DROP FUNCTION paperboat.runtime_carriers_valid(text,text,boolean,text[]);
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
 WHERE a.route_id=wanted_route AND (a.ready OR a.expires_at>now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now()))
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
CREATE OR REPLACE FUNCTION paperboat.manageable_tunnel_ids(actor text, workspace_set boolean, workspace_team text, q text, state text, owner text, machine text, after_created_at timestamp with time zone, after_id text, row_limit integer)
 RETURNS SETOF text
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $function$
 WITH rules AS (
   -- The allow rules for tunnel_manage in the account's teams whose subject may be the account (any role: a superset).
   SELECT tm.team_id, r.policy_id, r.target_kind, r.target_id FROM team_members AS tm
   JOIN workspace_policies AS p ON p.team_id = tm.team_id
   JOIN workspace_policy_rules AS r ON r.policy_id = p.id AND r.action = 'tunnel_manage' AND NOT r.deny
   WHERE tm.account_id = actor AND tm.active
     AND (r.subject_kind IN ('all', 'role') OR (r.subject_kind = 'account' AND r.subject_id = actor)
       OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups AS g
         WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), targets AS (
   SELECT r.team_id, r.target_id AS machine_id FROM rules AS r WHERE r.target_kind = 'machine'
   UNION
   SELECT r.team_id, tg.machine_id FROM rules AS r
   JOIN workspace_policy_tags AS tg ON tg.policy_id = r.policy_id AND tg.tag = r.target_id WHERE r.target_kind = 'tag'
 ), hosts AS (
   SELECT m.id FROM user_machines AS m WHERE m.user_id = actor AND m.owner_team_id IS NULL
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN targets AS t ON t.team_id = b.team_id AND t.machine_id = b.resource_id
   WHERE b.resource_kind = 'machine' AND b.active
   UNION
   SELECT b.resource_id FROM team_resource_bindings AS b JOIN rules AS r ON r.team_id = b.team_id AND r.target_kind = 'all_machines'
   WHERE b.resource_kind = 'machine' AND b.active
 ), candidates AS MATERIALIZED (
  SELECT t.* FROM tunnels AS t
  WHERE t.created_by_host_id IN (SELECT hosts.id FROM hosts)
    AND (t.account_id = actor OR t.access_mode IN ('private', 'team'))
    AND (q='' OR position(lower(q) in lower(t.id||' '||t.name||' '||t.stable_endpoint||' '||t.created_by_host_id))>0)
    AND CASE state
      WHEN '' THEN t.desired_state<>'deleted'
      WHEN 'live' THEN t.desired_state='active' AND (t.expires_at IS NULL OR t.expires_at>now())
      WHEN 'expired' THEN t.desired_state='active' AND t.expires_at<=now()
      ELSE t.desired_state=state END
    AND (owner='' OR (owner='mine' AND t.account_id=actor) OR (owner='shared' AND t.account_id<>actor) OR t.account_id=owner)
    AND (machine='' OR t.created_by_host_id=machine)
    AND (after_created_at IS NULL OR (t.created_at, t.id) < (after_created_at, after_id))
 ), used AS MATERIALIZED (
  SELECT m.* FROM user_machines AS m WHERE m.deleted_at IS NULL AND m.id IN (SELECT t.created_by_host_id FROM candidates AS t)
 ), host_rights AS MATERIALIZED (
  SELECT m.id, machine_capability_allowed(actor, m.id, 'tunnel_manage') AS manage FROM used AS m
 ), team_rights AS MATERIALIZED (
  SELECT m.id, t.team_id, workspace_publisher_host_capability_allowed(actor, t.team_id, m.id, 'tunnel_manage') AS manage
  FROM used AS m CROSS JOIN (SELECT c.owner_team_id AS team_id FROM candidates AS c WHERE c.owner_team_id IS NOT NULL
   UNION SELECT workspace_team WHERE workspace_team IS NOT NULL) AS t
 )
 -- Newest first, decided one row at a time until the page is full (OFFSET 0 keeps the order below the filter);
 -- the permission checks run only for the rows that get that far.
 SELECT x.id FROM (
  SELECT t.id, t.account_id, t.owner_team_id, t.access_mode, t.deleted_at IS NOT NULL AS deleted, m.id AS host_id,
   m.user_id AS host_user, m.owner_team_id AS host_team, m.configured_capabilities AS host_capabilities,
   h.manage AS host_manage, own.manage AS own_team_manage, ws.manage AS ws_team_manage
  FROM candidates AS t JOIN used AS m ON m.id = t.created_by_host_id
   LEFT JOIN host_rights AS h ON h.id = m.id
   LEFT JOIN team_rights AS own ON own.id = m.id AND own.team_id = t.owner_team_id
   LEFT JOIN team_rights AS ws ON ws.id = m.id AND ws.team_id = workspace_team
  ORDER BY t.created_at DESC, t.id DESC OFFSET 0
 ) AS x
 WHERE tunnel_management_decision(actor, x.id, x.account_id, x.owner_team_id, x.access_mode, x.deleted, x.host_user,
   x.host_team, x.host_capabilities, x.own_team_manage, x.host_manage)
  AND (NOT workspace_set OR workspace_tunnel_management_decision(actor, workspace_team, x.id, x.account_id, x.owner_team_id,
   x.access_mode, x.host_user, x.host_team, x.host_capabilities, x.ws_team_manage))
 LIMIT row_limit;
$function$;
-- +goose StatementEnd
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_team;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.terminal_browser_access_policies_emails;
