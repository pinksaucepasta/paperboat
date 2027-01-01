-- +goose Up
-- Who reaches, sees and publishes a service is up to the workspace it was made in (1283), never to another one its machine is in.
SET LOCAL lock_timeout = '5s';

-- 1163's, for the services of the policy's own workspace alone.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_policy_rules(actor text, policy bigint, actor_role text, service text) RETURNS TABLE(deny boolean, ports int4range, part inet)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 IF NOT EXISTS(SELECT 1 FROM machine_port_names n JOIN workspace_policies w ON w.id = service_policy_rules.policy
  AND (w.team_id = n.owner_team_id OR w.owner_account = n.owner_account_id) WHERE n.id = service_policy_rules.service) THEN RETURN; END IF;
 RETURN QUERY WITH r AS MATERIALIZED (
  SELECT r.* FROM workspace_policy_rules r WHERE r.policy_id = service_policy_rules.policy AND r.action = 'private_access'
   AND r.target_kind IN ('service', 'machine_services', 'all_services')
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = service_policy_rules.actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = actor_role OR (r.subject_id = 'admin' AND actor_role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id
      AND g.account_id = service_policy_rules.actor)))
 )
 -- a rule on an app of a device is about its port alone
 SELECT r.deny, CASE WHEN r.service_kind = 'host_port' THEN r.ports * int4range(r.service_port, r.service_port, '[]') ELSE r.ports END,
  CASE WHEN NOT c.whole THEN lan_reached(d.target) END
 FROM r CROSS JOIN machine_port_names n
 LEFT JOIN machine_port_names named ON r.deny AND r.target_kind = 'service' AND named.id = r.target_id -- where the service is now, else what it was
 CROSS JOIN LATERAL (SELECT service_range_kind(r.service_range, coalesce(named.kind, r.service_kind)) AS kind,
  coalesce(r.service_range, named.target, r.service_target) AS target, coalesce(named.port, r.service_port) AS port,
  r.deny AND r.target_kind = 'service' AND r.service_machine = n.machine_id AS closing) d
 CROSS JOIN LATERAL (SELECT CASE
  WHEN r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
   OR (r.target_kind = 'service' AND r.target_id = n.id AND r.service_range IS NULL) THEN true
  WHEN d.closing AND service_target_closes(d.kind, d.target, d.port, n.kind, n.target, n.port) THEN true
  WHEN r.target_kind = 'service' AND r.target_id = n.id THEN false
  WHEN d.closing AND n.kind = 'subnet' AND service_target_closes(n.kind, n.target, NULL, d.kind, d.target, d.port) THEN false END AS whole) c
 WHERE n.id = service_policy_rules.service AND c.whole IS NOT NULL
 UNION ALL
 -- the addresses a followed device left (1152)
 SELECT true, CASE WHEN r.service_kind = 'host_port' THEN r.ports * int4range(r.service_port, r.service_port, '[]') ELSE r.ports END,
  CASE WHEN NOT c.whole THEN lan_reached(f.target) END
 FROM r JOIN machine_service_former_targets f ON f.service_id = r.target_id CROSS JOIN machine_port_names n
 CROSS JOIN LATERAL (SELECT CASE WHEN service_target_closes(f.kind, f.target, f.port, n.kind, n.target, n.port) THEN true
  WHEN n.kind = 'subnet' AND service_target_closes(n.kind, n.target, NULL, f.kind, f.target, f.port) THEN false END AS whole) c
 WHERE n.id = service_policy_rules.service AND r.deny AND r.target_kind = 'service' AND r.service_range IS NULL
  AND r.service_machine = n.machine_id AND c.whole IS NOT NULL;
END
$$;
-- +goose StatementEnd

-- 1163's: "every service" of a policy is every one of its workspace.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_denies(actor text, team text, machine text, port integer) RETURNS TABLE(kind text, target text)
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
 SELECT service_range_kind(r.service_range, coalesce(n.kind, r.service_kind)), coalesce(r.service_range, n.target, r.service_target) FROM r LEFT JOIN machine_port_names n ON n.id = r.target_id
  WHERE r.target_kind = 'service' AND r.service_machine = service_denies.machine
   AND coalesce(coalesce(n.port, r.service_port) = service_denies.port, true)
 UNION ALL
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND n.owner_team_id IS NOT DISTINCT FROM service_denies.team AND (n.scope = 'machine' OR n.kind <> 'port')
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND coalesce(n.port = service_denies.port, true)
 UNION ALL
 SELECT f.kind, f.target FROM r JOIN machine_service_former_targets f ON f.machine_id = service_denies.machine
  WHERE coalesce(f.port = service_denies.port, true) AND CASE r.target_kind WHEN 'service' THEN r.target_id = f.service_id AND r.service_range IS NULL
    WHEN 'all_services' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id AND n.owner_team_id IS NOT DISTINCT FROM service_denies.team)
    WHEN 'machine_services' THEN r.target_id = f.machine_id AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id AND n.owner_team_id IS NOT DISTINCT FROM service_denies.team) ELSE false END;
END
$$;
-- +goose StatementEnd

-- 1163's: only the workspace a service was made in opens it, also to who published it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_open_addresses(actor text, team text, service text, port integer, addresses inet[]) RETURNS SETOF inet
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH s AS MATERIALIZED (
  SELECT n.id, n.kind, n.created_by, p.policy, p.open, p.role, CASE WHEN n.kind = 'host_port' THEN n.port ELSE service_open_addresses.port END AS asked
  FROM machine_port_names n
  JOIN user_machines m ON m.id = n.machine_id
  CROSS JOIN LATERAL (
   SELECT (SELECT w.id FROM workspace_policies w WHERE w.owner_account = service_open_addresses.actor) AS policy, true AS open, 'owner'::text AS role
    WHERE service_open_addresses.team IS NULL AND m.owner_team_id IS NULL AND m.user_id = service_open_addresses.actor
   UNION ALL
   -- A team that never saved a policy has none: its publishers still reach what they publish.
   SELECT w.id, coalesce(w.allow_private_access, false), CASE WHEN t.owner_account = service_open_addresses.actor THEN 'owner' ELSE member.role END
    FROM teams t LEFT JOIN workspace_policies w ON w.team_id = t.team_id
    JOIN team_members member ON member.team_id = t.team_id AND member.account_id = service_open_addresses.actor AND member.active
    WHERE t.team_id = service_open_addresses.team AND team_machine_bound_for(service_open_addresses.actor, service_open_addresses.team, m.id)
  ) p
  WHERE n.id = service_open_addresses.service AND n.owner_team_id IS NOT DISTINCT FROM service_open_addresses.team
   AND (n.owner_team_id IS NOT NULL OR n.owner_account_id = service_open_addresses.actor) AND (n.scope = 'machine' OR n.kind <> 'port')
   AND coalesce(service_open_addresses.port BETWEEN 1 AND 65535, true)
   AND (n.kind <> 'host_port' OR coalesce(service_open_addresses.port = n.port, true))
   AND (n.kind <> 'port' OR NOT EXISTS(SELECT 1 FROM service_denies(service_open_addresses.actor, service_open_addresses.team, m.id, n.port) d WHERE d.kind = 'port'))
 ), r AS MATERIALIZED (
  SELECT r.deny, r.ports, r.part FROM s CROSS JOIN LATERAL service_policy_rules(service_open_addresses.actor, s.policy, s.role, s.id) r
 ), a AS (
  SELECT u.ip FROM unnest(service_open_addresses.addresses) u(ip)
  UNION ALL SELECT NULL WHERE service_open_addresses.addresses IS NULL
  UNION ALL SELECT DISTINCT r.part FROM r WHERE service_open_addresses.addresses IS NULL AND NOT r.deny AND r.part IS NOT NULL
 )
 SELECT a.ip FROM s CROSS JOIN a CROSS JOIN LATERAL (
  SELECT coalesce(range_agg(r.ports) FILTER (WHERE r.deny), '{}'::int4multirange) AS denied,
   coalesce(range_agg(r.ports) FILTER (WHERE NOT r.deny), '{}'::int4multirange) AS allowed
  FROM r WHERE r.part IS NULL OR a.ip <<= r.part) x
 WHERE NOT x.denied @> CASE WHEN s.asked IS NULL THEN int4range(1, 65536) ELSE int4range(s.asked, s.asked, '[]') END
  AND ((s.kind <> 'port' AND s.created_by = service_open_addresses.actor)
   OR (s.open AND CASE WHEN s.asked IS NULL THEN NOT isempty(x.allowed - x.denied) ELSE x.allowed @> s.asked END));
END
$$;
-- +goose StatementEnd

-- 1163's, in the service's own workspace.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.viewer_reaches_service(viewer text, service text, lan_address text DEFAULT NULL) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = service AND n.kind <> 'port' AND service_reach_allowed(viewer, n.owner_team_id, n.id, NULL, lan_address)));
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.viewer_subnet_hosts(viewer text, service text) RETURNS TABLE(found inet)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT DISTINCT a.ip FROM machine_port_names n
 CROSS JOIN LATERAL service_open_addresses(viewer, n.owner_team_id, n.id, NULL, ARRAY(SELECT h.ip FROM machine_subnet_hosts h WHERE h.service_id = n.id)) a(ip)
 WHERE n.id = service AND n.kind = 'subnet';
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_lan_service_authorities(actor text, machine text, service text, port integer, lan_address text DEFAULT NULL)
    RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, n.id AS service_id, n.owner_team_id AS service_team FROM machine_port_names n
 JOIN user_machines m ON m.id = n.machine_id JOIN users owner ON owner.id = m.user_id AND owner.status = 'active'
 WHERE n.id = service AND m.id = machine AND n.kind <> 'port'
 AND machine_lan_service_authorities.port BETWEEN 1 AND 65535
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'lan_service'::text, h.service_id, 1::bigint, h.service_team FROM host h
 WHERE service_reach_allowed(actor, h.service_team, h.service_id, machine_lan_service_authorities.port, lan_address);
$$;
-- +goose StatementEnd

-- What a scoped token or a recipe covers is in its own workspace.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.api_token_scope_allows_service(token text, service text, port integer, lan_address text DEFAULT NULL) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r JOIN machine_port_names n ON n.id = service AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id
    WHERE r.token_id = t.id AND r.action = 'private_access'
     AND (api_token_scope_allows_service.port IS NULL OR r.ports @> api_token_scope_allows_service.port)
     AND ((r.target_kind = 'service' AND r.target_id = n.id
       AND (lan_address IS NULL OR r.service_range IS NULL OR lan_address::inet <<= r.service_range::inet)) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
       OR r.target_kind = 'all_services'))));
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.api_token_scope_sees(token text, machine text, actions text[]) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM api_tokens t
  WHERE t.id = token AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (t.scope IS NULL OR EXISTS (
    SELECT 1 FROM api_token_scope_rules r
    LEFT JOIN workspace_policies p ON (t.team_id IS NOT NULL AND p.team_id = t.team_id) OR (t.team_id IS NULL AND p.owner_account = t.account_id)
    WHERE r.token_id = t.id AND (actions IS NULL OR r.action = ANY(actions))
     AND (r.target_kind = 'all_machines'
       OR (r.target_kind IN ('machine', 'machine_services') AND r.target_id = machine)
       OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine))
       OR (r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id AND (n.scope = 'machine' OR n.kind <> 'port')
        AND (r.target_kind = 'all_services' OR n.id = r.target_id)))))));
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.recipe_reach_allows_service(recipe text, service text, port integer, lan_address text DEFAULT NULL) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM recipes t
  JOIN recipe_reach_rules r ON r.recipe_id = t.id
  JOIN machine_port_names n ON n.id = service AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id
  WHERE t.id = recipe AND t.revoked_at IS NULL AND r.action = 'private_access'
   AND (recipe_reach_allows_service.port IS NULL OR r.ports @> recipe_reach_allows_service.port)
   AND ((r.target_kind = 'service' AND r.target_id = n.id
       AND (lan_address IS NULL OR r.service_range IS NULL OR lan_address::inet <<= r.service_range::inet)) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
     OR r.target_kind = 'all_services'));
$$;
-- +goose StatementEnd

-- 1163's: a device another workspace published on this machine is not named here.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.subnet_devices(service text, actor text, in_team boolean, admin boolean, token text)
    RETURNS TABLE(ip inet, address inet, ports text, name text, checked_at timestamptz, last_seen timestamptz, service_id text, ports_more boolean)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT h.ip, h.address, coalesce(h.ports, ''), coalesce(nullif(h.name, ''), h.label), h.ports_check_requested_at, h.gone_at, '', h.ports_more
  FROM machine_port_names s JOIN machine_subnet_hosts h ON h.service_id = s.id
  WHERE s.id = service AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = s.machine_id AND coalesce(p.owner_team_id, p.owner_account_id) = coalesce(s.owner_team_id, s.owner_account_id) AND p.kind = 'host' AND p.target = host(h.ip)
    AND coalesce(p.network = s.network, true))
   AND (NOT in_team OR admin OR machine_management_allowed(actor, s.machine_id) OR h.ip IN (SELECT v.found FROM viewer_subnet_hosts(actor, service) v))
   AND (token IS NULL OR api_token_scope_allows_service(token, s.id, NULL, host(h.ip)))
 UNION ALL
 SELECT p.target::inet, p.address, coalesce(p.ports, ''), p.name, p.ports_check_requested_at, p.gone_at, p.id, p.ports_more
  FROM machine_port_names s JOIN machine_port_names p ON p.machine_id = s.machine_id AND coalesce(p.owner_team_id, p.owner_account_id) = coalesce(s.owner_team_id, s.owner_account_id) AND p.kind = 'host'
  WHERE s.id = service AND s.kind = 'subnet' AND p.address IS NOT NULL AND coalesce(p.network = s.network, true)
   AND CASE WHEN p.target ~ '^[0-9.]+$|:' THEN p.target::inet <<= s.target::inet ELSE false END
   AND (NOT in_team OR admin OR machine_management_allowed(actor, p.machine_id) OR viewer_reaches_service(actor, p.id))
   AND (token IS NULL OR api_token_scope_sees_item(token, 'service', p.id))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_audience(team text, machine text) RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH p AS (SELECT id, allow_private_access FROM workspace_policies WHERE team_id = team),
 caps(action) AS (SELECT unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access','exit_node','inspect','replay','recording_view'])),
 targeted AS (
  SELECT r.*, false AS service FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id JOIN caps USING (action)
  WHERE r.target_kind = 'machine' AND r.target_id = machine
  UNION ALL
  SELECT r.*, false FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id JOIN caps USING (action)
  WHERE r.target_kind = 'all_machines'
  UNION ALL
  SELECT r.*, false FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id JOIN caps USING (action)
  WHERE r.target_kind = 'tag'
   AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine)
  UNION ALL
  SELECT r.*, true FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = 'private_access' AND NOT r.deny AND (r.target_kind = 'machine_services' AND r.target_id = machine
   OR r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.owner_team_id = team AND (n.scope = 'machine' OR n.kind <> 'port')
    AND (r.target_kind = 'all_services' OR n.id = r.target_id)))
 ), members AS (
  SELECT member.account_id, CASE WHEN t.owner_account = member.account_id THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.active
 ), matching AS (
  SELECT a.account_id, r.action, r.service, r.deny, r.ports FROM targeted r JOIN members a ON
      r.subject_kind = 'all'
   OR (r.subject_kind = 'account' AND r.subject_id = a.account_id)
   OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
   OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = a.account_id))
 ), granted AS (
  SELECT account_id, action,
   coalesce(range_agg(ports) FILTER (WHERE NOT deny), '{}'::int4multirange)
    - coalesce(range_agg(ports) FILTER (WHERE deny), '{}'::int4multirange) AS ports
  FROM matching GROUP BY account_id, action, service
 )
 SELECT DISTINCT account_id FROM granted
 WHERE NOT isempty(ports) AND (action <> 'private_access' OR coalesce((SELECT allow_private_access FROM p), false));
$$;
-- +goose StatementEnd

-- 1142's: a tunnel opens a service of its own workspace.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_service_stands(service text, actor text, team text, machine text, address text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS(SELECT 1 FROM machine_port_names n CROSS JOIN LATERAL (SELECT substring(tunnel_service_stands.address FROM ':([0-9]{1,5})$')::integer AS port) a
  WHERE n.id = service AND n.owner_team_id IS NOT DISTINCT FROM team AND coalesce(n.owner_account_id, actor) = actor AND tunnel_service_address(service, machine, a.port) = tunnel_service_stands.address
   AND CASE WHEN n.kind = 'port' THEN EXISTS(SELECT 1 FROM machine_service_authorities(actor, machine, a.port) g WHERE g.team_id IS NOT DISTINCT FROM team)
    ELSE EXISTS(SELECT 1 FROM machine_lan_service_authorities(actor, machine, service, a.port) g WHERE g.team_id IS NOT DISTINCT FROM team) END)
$$;
-- +goose StatementEnd

-- 1109's, with the workspace of each.
DROP FUNCTION paperboat.viewer_blocked_services(text, text[]);
-- +goose StatementBegin
CREATE FUNCTION paperboat.viewer_blocked_services(viewer text, machines text[]) RETURNS TABLE(machine text, name text, workspace text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT DISTINCT n.machine_id, n.name || coalesce((SELECT '.' || d.name FROM machine_port_names d WHERE d.id = n.device_id), ''), coalesce(n.owner_team_id, 'personal') FROM (
   SELECT m.id AS machine_id, w.id AS policy, true AS open, 'owner'::text AS role FROM user_machines m JOIN workspace_policies w ON w.owner_account = viewer
    WHERE m.id = ANY(machines) AND m.owner_team_id IS NULL AND m.user_id = viewer
   UNION ALL
   SELECT b.resource_id, w.id, w.allow_private_access, CASE WHEN t.owner_account = viewer THEN 'owner' ELSE member.role END FROM team_resource_bindings b
    JOIN team_members member ON member.team_id = b.team_id AND member.account_id = viewer AND member.active
    JOIN teams t ON t.team_id = b.team_id JOIN workspace_policies w ON w.team_id = b.team_id
    WHERE b.resource_kind = 'machine' AND b.active AND b.resource_id = ANY(machines) AND team_machine_bound_for(viewer, b.team_id, b.resource_id)
  ) p JOIN machine_port_names n ON n.machine_id = p.machine_id AND n.kind <> 'port'
  WHERE EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = p.policy AND r.action = 'private_access' AND r.deny)
   AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, true))
   AND (n.created_by = viewer OR (p.open AND machine_management_allowed(viewer, n.machine_id)
    AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, false)))) AND NOT viewer_reaches_service(viewer, n.id);
END
$$;
-- +goose StatementEnd

-- 602's, for the policy of the workspace it is published in.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_publish_service_denied(actor text, team text, machine text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE WHEN machine_publish_service_denied.team IS NULL THEN machine_policy_denies(actor, machine, 'publish_service') ELSE EXISTS(
  SELECT 1 FROM user_machines m
  JOIN teams t ON t.team_id = machine_publish_service_denied.team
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
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = w.id AND tg.tag = r.target_id AND tg.machine_id = m.id)))) END;
$$;
-- +goose StatementEnd

-- 614's and 702's, with the workspace of a service.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.api_token_scope_sees_item(token text, kind text, id text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE api_token_scope_sees_item.kind
  WHEN 'machine' THEN api_token_scope_sees(token, api_token_scope_sees_item.id, NULL)
  WHEN 'terminal' THEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id = api_token_scope_sees_item.id
   AND api_token_scope_sees(token, s.user_machine_id, ARRAY['terminal']))
  WHEN 'service' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = api_token_scope_sees_item.id
   AND (api_token_scope_allows_service(token, n.id, NULL) OR n.kind = 'port' AND n.machine_id IS NOT NULL
    AND EXISTS(SELECT 1 FROM api_tokens t WHERE t.id = token AND n.owner_team_id IS NOT DISTINCT FROM t.team_id AND coalesce(n.owner_account_id, t.account_id) = t.account_id)
    AND api_token_scope_allows(token, n.machine_id, 'private_access', n.port)))
  WHEN 'preview' THEN EXISTS(SELECT 1 FROM preview_leases p WHERE p.id = api_token_scope_sees_item.id
   AND (api_token_scope_sees(token, p.owner_machine_id, ARRAY['preview_manage', 'inspect', 'replay']) OR EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
    WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'preview' AND r.target_id = p.id)))
  WHEN 'tunnel' THEN EXISTS(SELECT 1 FROM tunnels u WHERE u.id = api_token_scope_sees_item.id
   AND (api_token_scope_sees(token, u.created_by_host_id, ARRAY['tunnel_manage', 'inspect', 'replay']) OR EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
    WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'tunnel' AND r.target_id = u.id)))
  WHEN 'env' THEN EXISTS(SELECT 1 FROM api_token_scope_rules r JOIN api_tokens t ON t.id = r.token_id
   WHERE r.token_id = token AND t.revoked_at IS NULL AND t.expires_at > now() AND r.target_kind = 'env')
  ELSE false END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_sees_item(actor text, team text, kind text, id text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT CASE workspace_sees_item.kind
  WHEN 'machine' THEN EXISTS(SELECT 1 FROM user_machines m WHERE m.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN m.user_id = actor AND m.owner_team_id IS NULL
    ELSE m.owner_team_id = team OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active) END)
   OR team IS NULL AND EXISTS(SELECT 1 FROM phones p WHERE p.id = workspace_sees_item.id AND p.user_id = actor)
  WHEN 'terminal' THEN EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN s.owner_account = actor AND s.owner_team_id IS NULL
    ELSE s.owner_team_id = team OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'terminal_session' AND b.resource_id = s.id AND b.active)
     OR EXISTS(SELECT 1 FROM terminal_browser_access_policies p WHERE p.terminal_session_id = s.id AND p.audience = 'team' AND p.team_id = team) END)
  WHEN 'preview' THEN EXISTS(SELECT 1 FROM preview_leases p WHERE p.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN p.account_id = actor AND p.owner_team_id IS NULL
    ELSE p.owner_team_id = team OR p.owner_team_id IS NULL AND preview_bound_to_team(team, p.id, p.account_id) END)
  WHEN 'tunnel' THEN EXISTS(SELECT 1 FROM tunnels t WHERE t.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN t.account_id = actor AND t.owner_team_id IS NULL
    ELSE t.owner_team_id = team OR t.owner_team_id IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id = team AND b.resource_kind = 'tunnel' AND b.resource_id = t.id AND b.owner_account = t.account_id AND b.active) END)
  WHEN 'service' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = workspace_sees_item.id
   AND CASE WHEN team IS NULL THEN n.owner_account_id = actor ELSE n.owner_team_id = team END)
  WHEN 'recording' THEN EXISTS(SELECT 1 FROM session_recordings r WHERE r.id = workspace_sees_item.id AND r.team_id = coalesce(team, 'personal:' || actor))
  WHEN 'inbox_request' THEN EXISTS(SELECT 1 FROM team_inbox_requests r WHERE r.request_id = workspace_sees_item.id AND r.team_id = team)
  ELSE true END;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
