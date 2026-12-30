-- +goose Up
-- A team's machine goes on when the account of the person who enrolled it is deleted or suspended: the newest definitions,
-- changed only where they ask for that account to be active. Which edges carry the machine is asked for the team's owner, as
-- its attach does (runtimeattachment.workspaceAccountSQL).
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_authorities(actor text, machine text, port integer) RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.* FROM user_machines m JOIN users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
 WHERE m.id=machine AND port BETWEEN 1 AND 65535 AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 AND m.state NOT IN ('pending','revoked','deleted') AND m.seat_state='occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id=actor AND u.status='active')
 AND NOT machine_policy_denies_port(actor, m.id, 'private_access', port)
 ), explicit AS (
 SELECT 'lazy_policy'::text kind,p.id,p.generation,p.account_id,p.access_mode,NULL::text owner_team_id FROM host m JOIN lazy_access_policies p ON p.machine_id=m.id
 WHERE p.authorization_source='explicit' AND p.installation_generation=m.installation_generation AND p.deleted_at IS NULL AND p.expires_at>now()
 AND p.target_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 UNION ALL
 SELECT 'tunnel',t.id,r.generation,t.account_id,t.access_mode,t.owner_team_id FROM host m JOIN tunnels t ON t.created_by_host_id=m.id JOIN tunnel_routes r ON r.tunnel_id=t.id
 WHERE t.account_id=m.user_id AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
 AND r.protocol='private_tcp' AND r.desired_state='active' AND r.deleted_at IS NULL AND r.origin_address IN ('127.0.0.1:'||port,'[::1]:'||port)
 ), named AS (
 SELECT n.id FROM host m JOIN machine_port_names n ON n.machine_id=m.id AND n.scope='machine' AND n.kind='port' AND n.port=machine_service_authorities.port
 )
 SELECT e.kind,e.id,e.generation,NULL::text FROM explicit e CROSS JOIN host m
 WHERE m.owner_team_id IS NULL AND m.user_id=actor AND e.account_id=m.user_id AND e.access_mode='private' AND e.owner_team_id IS NULL
 AND NOT EXISTS(SELECT 1 FROM service_denies(actor,NULL,m.id,machine_service_authorities.port) d WHERE d.kind='port')
 UNION ALL
 SELECT e.kind,e.id,e.generation,b.team_id FROM explicit e CROSS JOIN host m
 JOIN team_resource_bindings b ON b.resource_kind=e.kind AND b.resource_id=e.id AND b.owner_account=m.user_id AND b.active
 JOIN teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
 JOIN team_members member ON member.team_id=b.team_id AND member.account_id=actor AND member.active
 JOIN team_resource_grants g ON g.team_id=b.team_id AND g.account_id=actor AND g.resource_kind=e.kind AND g.resource_id=e.id AND g.active AND g.permission IN ('use','manage')
 WHERE team_paid_entitled(b.team_id) AND team_member_sso_ok(b.team_id,actor) AND (e.owner_team_id IS NULL OR e.owner_team_id=b.team_id) AND (e.owner_team_id=b.team_id OR (m.owner_team_id IS NULL AND e.access_mode='team') OR m.owner_team_id=b.team_id)
 AND NOT EXISTS(SELECT 1 FROM service_denies(actor,b.team_id,m.id,machine_service_authorities.port) d WHERE d.kind='port')
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,NULL::text FROM host m
 WHERE m.owner_team_id IS NULL AND m.user_id=actor AND NOT EXISTS(SELECT 1 FROM service_denies(actor,NULL,m.id,machine_service_authorities.port) d WHERE d.kind='port')
  AND (((port IN (80,443) OR port>=1024) AND m.personal_auto_enabled)
  OR EXISTS(SELECT 1 FROM named n WHERE service_reach_allowed(actor,NULL,n.id,port)))
 UNION ALL
 SELECT 'automatic',m.id,m.machine_service_policy_generation,b.team_id FROM host m
 JOIN team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=m.id AND b.active
 WHERE NOT EXISTS(SELECT 1 FROM service_denies(actor,b.team_id,m.id,machine_service_authorities.port) d WHERE d.kind='port')
  AND (team_machine_port_allowed(actor,b.team_id,m.id,port) OR EXISTS(SELECT 1 FROM named n WHERE service_reach_allowed(actor,b.team_id,n.id,port)))
 ;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.peer_network_access_sessions(wanted_account text, wanted_endpoint text, at_time timestamptz, admitted text[])
 RETURNS TABLE(id text, cli text, machine text, cli_account text, machine_account text, expiry timestamptz, granted json, terminal_session text, session_role text)
 LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
#variable_conflict use_column
BEGIN RETURN QUERY
 SELECT a.id,a.cli_client_session_id,a.user_machine_id,a.user_id,m.user_id,a.expires_at,array_to_json(a.capabilities),coalesce(a.terminal_session_id,''),coalesce(a.terminal_role,'')
  FROM paperboat.user_machine_access_sessions a
  JOIN paperboat.cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
  JOIN paperboat.user_machines m ON m.id=a.user_machine_id AND m.environment_id=a.environment_id AND m.revoked_at IS NULL AND m.deleted_at IS NULL
  JOIN paperboat.control_environments e ON e.id=a.environment_id AND e.owner_user_id=m.user_id AND e.desired_state='active' AND e.revoked_at IS NULL
  JOIN paperboat.users actor ON actor.id=a.user_id AND actor.status='active'
  JOIN paperboat.users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
  WHERE a.state='active' AND a.revoked_at IS NULL
 AND (a.expires_at>at_time OR a.id=ANY(admitted))
  AND ((a.cli_client_session_id=wanted_endpoint AND a.user_id=wanted_account) OR (a.user_machine_id=wanted_endpoint AND m.user_id=wanted_account))
  AND ((a.machine_service_source_kind IS NOT NULL AND paperboat.machine_service_session_allowed(a.id))
   OR (a.terminal_role IN ('viewer','interactive') AND a.team_id IS NOT NULL AND m.state='online' AND m.online AND m.configured_capabilities @> ARRAY['terminal_host'] AND m.observed_capabilities @> ARRAY['terminal_host']
   AND paperboat.terminal_session_role(a.user_id,a.terminal_session_id)=a.terminal_role
   AND EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members tm ON tm.team_id=t.team_id AND tm.account_id=a.user_id JOIN paperboat.team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind='terminal_session' AND b.resource_id=a.terminal_session_id AND b.active LEFT JOIN paperboat.team_terminal_session_grants sg ON sg.team_id=t.team_id AND sg.terminal_session_id=a.terminal_session_id AND sg.audience='selected_member' AND sg.account_id=a.user_id LEFT JOIN paperboat.team_terminal_session_grants ag ON ag.team_id=t.team_id AND ag.terminal_session_id=a.terminal_session_id AND ag.audience='all_members' WHERE t.team_id=a.team_id AND t.deleted_at IS NULL AND paperboat.team_paid_entitled(t.team_id) AND tm.active AND tm.membership_generation=a.terminal_membership_generation AND b.generation=a.terminal_binding_generation AND CASE WHEN sg.account_id IS NOT NULL THEN sg.generation ELSE ag.generation END=a.terminal_grant_generation))
   OR (a.machine_service_source_kind IS NULL AND coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NULL AND a.user_id=m.user_id AND m.owner_team_id IS NULL)
   OR (coalesce(a.terminal_role,'owner')='owner' AND a.team_id IS NOT NULL AND NOT ('private_access'=ANY(a.capabilities)) AND NOT EXISTS(
    SELECT 1 FROM unnest(a.capabilities) capability
    WHERE NOT paperboat.team_machine_capability_allowed(a.user_id,a.team_id,a.user_machine_id,capability))))
  -- Within the bound every client's newest session comes first, so one client's many cannot push out another's.
  ORDER BY (a.id=ANY(admitted)) DESC, (a.expires_at>at_time) DESC, row_number() OVER (PARTITION BY a.cli_client_session_id ORDER BY a.expires_at DESC, a.id), a.expires_at DESC, a.id LIMIT 257;
END $$;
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
 AND m.user_id=a.account_id AND (u.status='active' OR m.owner_team_id IS NOT NULL)
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND (paperboat.node_serves_runtime_carrier(n.id,coalesce((SELECT t.owner_account FROM teams t WHERE t.team_id=m.owner_team_id),a.account_id),m.owner_team_id) OR paperboat.machine_team_carrier_v1(m.id,a.account_id,n.id))
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 );
END
$function$;
-- +goose StatementEnd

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
 AND (a.ready OR a.expires_at>now()) AND (a.drain_until IS NULL OR (a.ready AND a.drain_until>now())) AND m.user_id=a.account_id AND (u.status='active' OR m.owner_team_id IS NOT NULL)
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.installation_generation=a.installation_generation AND m.worker_generation>=a.worker_generation
 AND m.public_identity_key=a.public_identity_key
 AND r.environment_id=m.environment_id AND r.desired_revision=a.route_revision
 AND r.kind='runtime_https_wss' AND r.desired_state IN ('attached','replacing') AND e.desired_state='active'
 AND n.process_epoch=a.edge_process_epoch AND (paperboat.node_serves_runtime_carrier(n.id,coalesce((SELECT t.owner_account FROM teams t WHERE t.team_id=m.owner_team_id),a.account_id),m.owner_team_id) OR paperboat.machine_team_carrier_v1(m.id,a.account_id,n.id))
 AND r.public_host=r.managed_public_host
 AND (NOT require_ready OR (a.ready AND n.carriers_reported_at>now()-interval '2 minutes'))
 ));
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
  WHERE j.user_id = j.account_id AND (j.status = 'active' OR j.owner_team_id IS NOT NULL)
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
 CROSS JOIN LATERAL (SELECT coalesce((SELECT t.owner_account FROM teams t WHERE t.team_id = w.owner_team_id), w.account_id) AS account OFFSET 0) stands
 CROSS JOIN LATERAL (SELECT CASE WHEN node.managed AND (node.allowed_account_ids IS NULL OR stands.account = ANY(node.allowed_account_ids))
    AND (w.owner_team_id IS NULL OR EXISTS(SELECT 1 FROM teams t WHERE t.team_id = w.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended)) THEN true
   ELSE node_serves_runtime_carrier(wanted_node, stands.account, w.owner_team_id) END AS serves OFFSET 0) own
 CROSS JOIN LATERAL unnest(w.routes, w.machines) x(route, machine)
 WHERE own.serves OR machine_team_carrier_v1(x.machine, w.account_id, wanted_node);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.control_account_config_sync_revocation() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_temp'
    AS $$
DECLARE
  environment record;
BEGIN
  IF OLD.status = 'active' AND NEW.status <> 'active' THEN
    FOR environment IN
      SELECT id
      FROM control_environments
      WHERE owner_user_id = NEW.id
        AND NOT EXISTS (SELECT 1 FROM live_user_machines m WHERE m.environment_id = control_environments.id AND m.owner_team_id IS NOT NULL)
    LOOP
      PERFORM revoke_config_sync_for_environment(environment.id);
    END LOOP;
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
