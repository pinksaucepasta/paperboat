-- +goose Up
-- Services (subnet routing) in the access policy. A published service (machine_port_names) is reached through
-- private_access on service: rules; the publisher of a host or subnet service reaches it by default (a deny on its ports
-- takes it), nobody else until a rule allows them, and a machine private_access rule never reaches it. A service: rule on
-- a port service means that port of the machine. exit_node: the owner of a personal machine may use it once offered,
-- others by an allow rule. publish_service: managers may, unless a deny in the machine's home policy matches.
-- shared/policy Compiled.Decide is the same evaluation in Go (TestServicePolicySQLMatchesGo). The functions lists and
-- authorizations call per row are PL/pgSQL with a generic plan (590 says why).
SET LOCAL lock_timeout = '5s';

-- Whether a deny on one published thing closes another of the same machine: the same port or target under another name, or
-- a host or range in a range (policy.Service.closes). A DNS name in a range is known only where it is resolved, on the machine.
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_target_closes(deny_kind text, deny_target text, deny_port integer, kind text, target text, port integer) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT coalesce(CASE WHEN deny_kind = 'port' OR kind = 'port' THEN deny_kind = kind AND deny_port = service_target_closes.port
  WHEN lower(deny_target) = lower(target) THEN true
  WHEN deny_kind = 'subnet' AND (kind = 'subnet' OR target ~ '^[0-9.]+$|:') THEN target::inet <<= deny_target::inet
  ELSE false END, false);
$$;
-- +goose StatementEnd

-- The ports one policy's allow (or deny) rules give an actor of role actor_role on a service of machine.
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_policy_ports(actor text, policy bigint, actor_role text, service text, machine text, want_deny boolean)
    RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(r.ports), '{}'::int4multirange) FROM workspace_policy_rules r
  WHERE r.policy_id = policy AND r.action = 'private_access' AND r.deny = want_deny
   AND ((r.target_kind = 'service' AND (r.target_id = service OR (want_deny AND r.service_machine = machine AND EXISTS(SELECT 1 FROM machine_port_names n
      LEFT JOIN machine_port_names named ON named.id = r.target_id -- where the service is now, else what it was
      WHERE n.id = service AND service_target_closes(coalesce(named.kind, r.service_kind), coalesce(named.target, r.service_target),
       coalesce(named.port, r.service_port), n.kind, n.target, n.port))))) OR (r.target_kind = 'machine_services' AND r.target_id = machine)
     OR r.target_kind = 'all_services')
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = actor_role OR (r.subject_id = 'admin' AND actor_role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = policy AND g.group_name = r.subject_id
      AND g.account_id = actor))));
END
$$;
-- +goose StatementEnd

-- What a deny in the policy of team (NULL: the personal workspace of the machine's owner) keeps actor from on port of
-- machine: the port itself (kind port: a deny on the machine or on a service naming that port), and published hosts and
-- subnets, whose targets stay closed through every other route of the machine too: a subnet that holds the host, another
-- service on the same address, and its exit node (nativeprivateaccess deniedTargets).
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_denies(actor text, team text, machine text, port integer) RETURNS TABLE(kind text, target text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH p AS (
  SELECT w.id, 'owner'::text AS role FROM workspace_policies w JOIN user_machines m ON m.user_id = w.owner_account AND m.owner_team_id IS NULL
   WHERE service_denies.team IS NULL AND w.owner_account = service_denies.actor AND m.id = service_denies.machine
  UNION ALL
  SELECT w.id, CASE WHEN t.owner_account = service_denies.actor THEN 'owner' ELSE member.role END FROM workspace_policies w
   JOIN teams t ON t.team_id = w.team_id
   JOIN team_members member ON member.team_id = t.team_id AND member.account_id = service_denies.actor AND member.active
   WHERE w.team_id = service_denies.team
 ), r AS (
  SELECT r.* FROM p JOIN workspace_policy_rules r ON r.policy_id = p.id
  WHERE r.action = 'private_access' AND r.deny AND r.ports @> service_denies.port
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = service_denies.actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = p.role OR (r.subject_id = 'admin' AND p.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id
      AND g.account_id = service_denies.actor)))
 )
 SELECT 'port'::text, NULL::text FROM r WHERE r.target_kind = 'all_machines' OR (r.target_kind = 'machine' AND r.target_id = service_denies.machine)
   OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = r.policy_id AND tg.tag = r.target_id
    AND tg.machine_id = service_denies.machine))
 UNION ALL
 SELECT coalesce(n.kind, r.service_kind), coalesce(n.target, r.service_target) FROM r LEFT JOIN machine_port_names n ON n.id = r.target_id
  WHERE r.target_kind = 'service' AND r.service_machine = service_denies.machine
   AND (coalesce(n.kind, r.service_kind) <> 'port' OR coalesce(n.port, r.service_port) = service_denies.port)
 UNION ALL
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND n.scope = 'machine'
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND (n.kind <> 'port' OR n.port = service_denies.port);
END
$$;
-- +goose StatementEnd

-- Whether the policy of team (NULL: the personal workspace of the machine's owner) lets actor reach service on port
-- (NULL: any port). The caller checks that the service is current (published, its ports, the machine live).
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_reach_allowed(actor text, team text, service text, port integer) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(service_reach_allowed.port BETWEEN 1 AND 65535, true) AND EXISTS(
  SELECT 1 FROM machine_port_names n
  JOIN user_machines m ON m.id = n.machine_id
  CROSS JOIN LATERAL (
   SELECT (SELECT w.id FROM workspace_policies w WHERE w.owner_account = actor) AS policy, true AS open, 'owner'::text AS role
    WHERE team IS NULL AND m.owner_team_id IS NULL AND m.user_id = actor
   UNION ALL
   -- A team that never saved a policy has none: its publishers still reach what they publish.
   SELECT w.id, coalesce(w.allow_private_access, false), CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END
    FROM teams t LEFT JOIN workspace_policies w ON w.team_id = t.team_id
    JOIN team_members member ON member.team_id = t.team_id AND member.account_id = actor AND member.active
    WHERE t.team_id = team AND team_machine_bound_for(actor, team, m.id)
  ) p
  CROSS JOIN LATERAL (SELECT service_policy_ports(actor, p.policy, p.role, n.id, m.id, true) AS denied,
   service_policy_ports(actor, p.policy, p.role, n.id, m.id, false) AS allowed) x
  WHERE n.id = service AND n.scope = 'machine'
   AND (n.kind <> 'port' OR NOT EXISTS(SELECT 1 FROM service_denies(actor, team, m.id, n.port) d WHERE d.kind = 'port'))
   -- machine_port_names has a port column: the parameter is named in full
   AND NOT x.denied @> CASE WHEN service_reach_allowed.port IS NULL THEN int4range(1, 65536)
    ELSE int4range(service_reach_allowed.port, service_reach_allowed.port, '[]') END
   AND ((n.kind <> 'port' AND n.created_by = actor)
     OR (p.open AND CASE WHEN service_reach_allowed.port IS NULL THEN NOT isempty(x.allowed - x.denied)
      ELSE x.allowed @> service_reach_allowed.port END))));
END
$$;
-- +goose StatementEnd

-- Whether viewer may reach a published host or subnet service on at least one port now, under the personal workspace of
-- its machine's owner or a team the machine is shared with: what the viewer snapshot, the service lists and wake ask.
-- A grant checks its exact port again (machine_lan_service_authorities).
-- +goose StatementBegin
CREATE FUNCTION paperboat.viewer_reaches_service(viewer text, service text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = service AND n.kind <> 'port' AND (service_reach_allowed(viewer, NULL, n.id, NULL)
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind = 'machine' AND b.resource_id = n.machine_id AND b.active
   AND service_reach_allowed(viewer, b.team_id, n.id, NULL)))));
END
$$;
-- +goose StatementEnd

-- The hosts and subnets of machines a deny takes from viewer altogether, so their computer can say that a rule blocks them:
-- only what an allow or having published it would give, so that a deny never tells of a service.
-- +goose StatementBegin
CREATE FUNCTION paperboat.viewer_blocked_services(viewer text, machines text[]) RETURNS TABLE(machine text, name text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT DISTINCT n.machine_id, n.name FROM (
   SELECT m.id AS machine_id, w.id AS policy, true AS open, 'owner'::text AS role FROM user_machines m JOIN workspace_policies w ON w.owner_account = viewer
    WHERE m.id = ANY(machines) AND m.owner_team_id IS NULL AND m.user_id = viewer
   UNION ALL
   SELECT b.resource_id, w.id, w.allow_private_access, CASE WHEN t.owner_account = viewer THEN 'owner' ELSE member.role END FROM team_resource_bindings b
    JOIN team_members member ON member.team_id = b.team_id AND member.account_id = viewer AND member.active
    JOIN teams t ON t.team_id = b.team_id JOIN workspace_policies w ON w.team_id = b.team_id
    WHERE b.resource_kind = 'machine' AND b.active AND b.resource_id = ANY(machines) AND team_machine_bound_for(viewer, b.team_id, b.resource_id)
  ) p JOIN machine_port_names n ON n.machine_id = p.machine_id AND n.scope = 'machine' AND n.kind <> 'port'
  WHERE EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = p.policy AND r.action = 'private_access' AND r.deny)
   AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, true))
   AND (n.created_by = viewer OR (p.open AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, false)))) AND NOT viewer_reaches_service(viewer, n.id);
END
$$;
-- +goose StatementEnd

-- The authorities under which actor may reach a published host or subnet service of machine on port, like
-- machine_service_authorities: the personal workspace of the machine's owner and every team it is shared with. Any
-- TCP port the policy allows: the service's own port list only decides which local listeners raw TCP apps get.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_lan_service_authorities(actor text, machine text, service text, port integer)
    RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, n.id AS service_id FROM machine_port_names n
 JOIN user_machines m ON m.id = n.machine_id JOIN users owner ON owner.id = m.user_id AND owner.status = 'active'
 WHERE n.id = service AND m.id = machine AND n.kind IN ('host', 'subnet')
 AND machine_lan_service_authorities.port BETWEEN 1 AND 65535
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'lan_service'::text, h.service_id, 1::bigint, NULL::text FROM host h
 WHERE h.owner_team_id IS NULL AND h.user_id = actor AND service_reach_allowed(actor, NULL, h.service_id, machine_lan_service_authorities.port)
 UNION ALL
 SELECT 'lan_service', h.service_id, 1, b.team_id FROM host h
 JOIN team_resource_bindings b ON b.resource_kind = 'machine' AND b.resource_id = h.id AND b.active
 WHERE service_reach_allowed(actor, b.team_id, h.service_id, machine_lan_service_authorities.port);
$$;
-- +goose StatementEnd

-- Whether team's policy lets actor use machine as an exit node: its personal owner always, others by an allow rule
-- (exit_node is allow-only). The caller checks that the machine offers it.
-- +goose StatementBegin
CREATE FUNCTION paperboat.team_exit_node_allowed(actor text, team text, machine text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT team_machine_bound_for(actor, team, machine) AND (
  EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.owner_team_id IS NULL AND m.user_id = actor)
  OR NOT isempty(workspace_policy_rule_ports(actor, team, machine, 'exit_node')));
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_exit_authorities(actor text, machine text)
    RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id FROM user_machines m JOIN users owner ON owner.id = m.user_id AND owner.status = 'active'
 WHERE m.id = machine AND m.exit_node_offered
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'exit'::text, h.id, 1::bigint, NULL::text FROM host h WHERE h.owner_team_id IS NULL AND h.user_id = actor
 UNION ALL
 SELECT 'exit', h.id, 1, b.team_id FROM host h
 JOIN team_resource_bindings b ON b.resource_kind = 'machine' AND b.resource_id = h.id AND b.active
 WHERE team_exit_node_allowed(actor, b.team_id, h.id);
$$;
-- +goose StatementEnd

-- Whether a deny in machine's home policy (its owner's personal policy, or the owning team's) takes publish_service from
-- actor. Who manages the machine is machine_management_allowed's.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_publish_service_denied(actor text, machine text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT machine_policy_denies(actor, machine, 'publish_service') OR EXISTS(
  SELECT 1 FROM user_machines m
  JOIN teams t ON t.team_id = m.owner_team_id
  JOIN workspace_policies w ON w.team_id = t.team_id
  JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = 'publish_service' AND r.deny
  LEFT JOIN team_members member ON member.team_id = t.team_id AND member.account_id = actor AND member.active
  CROSS JOIN LATERAL (SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role) a
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND a.role IS NOT NULL AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.group_name = r.subject_id
      AND g.account_id = actor)))
   AND (r.target_kind = 'all_machines' OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = w.id AND tg.tag = r.target_id AND tg.machine_id = m.id))));
$$;
-- +goose StatementEnd

-- Whether an API token's scope (or a recipe's reach) covers reaching service on port (NULL: any port), as
-- api_token_scope_allows and recipe_reach_allows do for machines.
-- +goose StatementBegin
CREATE FUNCTION paperboat.api_token_scope_allows_service(token text, service text, port integer) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r JOIN machine_port_names n ON n.id = service
    WHERE r.token_id = t.id AND r.action = 'private_access'
     AND (api_token_scope_allows_service.port IS NULL OR r.ports @> api_token_scope_allows_service.port)
     AND ((r.target_kind = 'service' AND r.target_id = n.id) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
       OR r.target_kind = 'all_services'))));
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.recipe_reach_allows_service(recipe text, service text, port integer) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM recipes t
  JOIN recipe_reach_rules r ON r.recipe_id = t.id
  JOIN machine_port_names n ON n.id = service
  WHERE t.id = recipe AND t.revoked_at IS NULL AND r.action = 'private_access'
   AND (recipe_reach_allows_service.port IS NULL OR r.ports @> recipe_reach_allows_service.port)
   AND ((r.target_kind = 'service' AND r.target_id = n.id) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
     OR r.target_kind = 'all_services'));
$$;
-- +goose StatementEnd

-- 548's authorities, plus service: rules on a port service: that port of the machine, as the automatic source. A deny on
-- the service or on the machine takes the port on every one of these ways: the machine, the service, a private tunnel.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_authorities(actor text, machine text, port integer) RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.* FROM user_machines m JOIN users owner ON owner.id=m.user_id AND owner.status='active'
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
 WHERE team_paid_entitled(b.team_id) AND (e.owner_team_id IS NULL OR e.owner_team_id=b.team_id) AND (e.owner_team_id=b.team_id OR (m.owner_team_id IS NULL AND e.access_mode='team') OR m.owner_team_id=b.team_id)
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

-- A session's authority is re-read from its own source: a LAN service or an exit node, else the machine's ports.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_session_allowed(session text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM user_machine_access_sessions a
 JOIN cli_client_sessions c ON c.id=a.cli_client_session_id AND c.user_id=a.user_id AND c.state='active' AND c.revoked_at IS NULL
 CROSS JOIN LATERAL (
  SELECT * FROM machine_service_authorities(a.user_id,a.user_machine_id,a.machine_service_port) WHERE a.machine_service_source_kind NOT IN ('lan_service','exit')
  UNION ALL
  SELECT * FROM machine_lan_service_authorities(a.user_id,a.user_machine_id,a.machine_service_source_id,a.machine_service_port) WHERE a.machine_service_source_kind='lan_service'
  UNION ALL
  SELECT * FROM machine_exit_authorities(a.user_id,a.user_machine_id) WHERE a.machine_service_source_kind='exit'
 ) authority
 WHERE a.id=session AND a.state='active' AND a.revoked_at IS NULL
 AND authority.source_kind=a.machine_service_source_kind AND authority.source_id=a.machine_service_source_id
 AND authority.source_generation=a.machine_service_source_generation AND authority.team_id IS NOT DISTINCT FROM a.team_id
 AND a.machine_service_team_fence=machine_service_team_fence(a.user_id,a.user_machine_id,a.machine_service_source_kind,a.machine_service_source_id,a.team_id));
$$;
-- +goose StatementEnd

-- LAN service and exit sessions are fenced like automatic ones: the machine's team binding and the team policy version.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_team_fence(actor text, machine text, kind text, source text, team text) RETURNS text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN team IS NULL THEN 'personal' ELSE (
 SELECT jsonb_build_array(t.generation,member.membership_generation,b.generation,
 CASE WHEN kind IN ('automatic','lan_service','exit') THEN (SELECT p.version FROM workspace_policies p WHERE p.team_id=t.team_id)
 ELSE (SELECT g.generation FROM team_resource_grants g WHERE g.team_id=t.team_id AND g.account_id=actor AND g.resource_kind=kind AND g.resource_id=source AND g.active AND g.permission IN ('use','manage')) END)::text
 FROM teams t JOIN team_members member ON member.team_id=t.team_id AND member.account_id=actor AND member.active
 JOIN team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind=CASE WHEN kind IN ('automatic','lan_service','exit') THEN 'machine' ELSE kind END
  AND b.resource_id=CASE WHEN kind IN ('automatic','lan_service','exit') THEN machine ELSE source END AND b.active
 WHERE t.team_id=team AND t.deleted_at IS NULL
 ) END;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
