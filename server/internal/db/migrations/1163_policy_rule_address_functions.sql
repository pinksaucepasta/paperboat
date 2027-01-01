-- +goose Up
-- Rules, token scopes and recipe reaches about one IP or range of a published subnet (service_range, 1160 to 1162). A deny
-- of addresses closes them as a deny on a host or subnet published there does (602); an allow opens only them. Each
-- question about a service takes lan_address, an IP or range of it. shared/policy Compiled.Decide is the same evaluation.
SET LOCAL lock_timeout = '5s';

-- What a rule or question about addresses is, next to published hosts and subnets; without addresses it is what it names.
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_range_kind(service_range text, otherwise text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT CASE WHEN service_range IS NULL THEN otherwise WHEN strpos(service_range, '/') > 0 THEN 'subnet' ELSE 'host' END;
$$;
-- +goose StatementEnd

-- The address an IPv4-mapped, NAT64 or 6to4 address ends at, else the address or range itself (lanaddr.Reached).
-- +goose StatementBegin
CREATE FUNCTION paperboat.lan_reached(target text) RETURNS inet
    LANGUAGE sql IMMUTABLE
    AS $$
 SELECT CASE WHEN strpos(target, '/') > 0 OR b.start IS NULL THEN target::inet
  ELSE concat_ws('.', get_byte(b.raw, b.start), get_byte(b.raw, b.start + 1), get_byte(b.raw, b.start + 2), get_byte(b.raw, b.start + 3))::inet END
 FROM (SELECT inet_send(target::inet) AS raw, -- four bytes of header, then the address
  CASE WHEN target::inet <<= '64:ff9b::/96' OR target::inet <<= '::ffff:0:0/96' THEN 16 WHEN target::inet <<= '2002::/16' THEN 6 END AS start) b;
$$;
-- +goose StatementEnd

-- 602's, for addresses that end at another one too.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_target_closes(deny_kind text, deny_target text, deny_port integer, kind text, target text, port integer) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT coalesce(CASE WHEN deny_kind = 'port' OR kind = 'port' THEN deny_kind = kind AND deny_port = service_target_closes.port
  WHEN lower(deny_target) = lower(target) THEN true
  WHEN deny_target !~ '^[0-9.]+$|:|/' OR target !~ '^[0-9.]+$|:|/' OR deny_kind <> 'subnet' AND kind = 'subnet' THEN false
  ELSE lan_reached(target) <<= lan_reached(deny_target) END, false);
$$;
-- +goose StatementEnd

-- The rules of one policy about private access that are for an actor of role actor_role and touch a service: all of it (part
-- NULL), or for a subnet only the address or range part of it. A deny touches what has the same target under another name too.
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_policy_rules(actor text, policy bigint, actor_role text, service text) RETURNS TABLE(deny boolean, ports int4range, part inet)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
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

-- The ports one policy's allow (or deny) rules give an actor of role actor_role on all of a service of machine, or on all of
-- lan_address in it.
DROP FUNCTION paperboat.service_policy_ports(text, bigint, text, text, text, boolean);
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_policy_ports(actor text, policy bigint, actor_role text, service text, machine text, want_deny boolean, lan_address text DEFAULT NULL)
    RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(r.ports), '{}'::int4multirange) FROM service_policy_rules(actor, policy, actor_role, service) r
  WHERE r.deny = want_deny AND (r.part IS NULL OR lan_address::inet <<= r.part));
END
$$;
-- +goose StatementEnd

-- 1152's, with the addresses of a subnet a deny names.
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
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND (n.scope = 'machine' OR n.kind <> 'port')
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND coalesce(n.port = service_denies.port, true)
 UNION ALL
 SELECT f.kind, f.target FROM r JOIN machine_service_former_targets f ON f.machine_id = service_denies.machine
  WHERE coalesce(f.port = service_denies.port, true) AND CASE r.target_kind WHEN 'service' THEN r.target_id = f.service_id AND r.service_range IS NULL
    WHEN 'all_services' THEN EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id)
    WHEN 'machine_services' THEN r.target_id = f.machine_id AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = f.service_id) ELSE false END;
END
$$;
-- +goose StatementEnd

-- Which of addresses (IPs or ranges of a published subnet; a NULL one is all of the service) the policy of team (NULL: the
-- personal workspace of the machine's owner) lets actor reach on port (NULL: any port). Without addresses: the service as a
-- whole and what allow rules name in it. The rules are read once, whatever the number of addresses.
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_open_addresses(actor text, team text, service text, port integer, addresses inet[]) RETURNS SETOF inet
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
  WHERE n.id = service_open_addresses.service AND (n.scope = 'machine' OR n.kind <> 'port')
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

-- Whether the policy of team (NULL: the personal workspace of the machine's owner) lets actor reach service on port
-- (NULL: any port) at lan_address (NULL: any address: a rule for some addresses of a subnet is enough).
DROP FUNCTION paperboat.service_reach_allowed(text, text, text, integer);
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_reach_allowed(actor text, team text, service text, port integer, lan_address text DEFAULT NULL) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM service_open_addresses(actor, team, service, port, CASE WHEN lan_address IS NOT NULL THEN ARRAY[lan_address::inet] END)));
END
$$;
-- +goose StatementEnd

-- 602's, for one address of a subnet too.
DROP FUNCTION paperboat.viewer_reaches_service(text, text);
-- +goose StatementBegin
CREATE FUNCTION paperboat.viewer_reaches_service(viewer text, service text, lan_address text DEFAULT NULL) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM machine_port_names n WHERE n.id = service AND n.kind <> 'port' AND (service_reach_allowed(viewer, NULL, n.id, NULL, lan_address)
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind = 'machine' AND b.resource_id = n.machine_id AND b.active
   AND service_reach_allowed(viewer, b.team_id, n.id, NULL, lan_address)))));
END
$$;
-- +goose StatementEnd

-- The found hosts of a published subnet that viewer may reach on at least one port.
-- +goose StatementBegin
CREATE FUNCTION paperboat.viewer_subnet_hosts(viewer text, service text) RETURNS TABLE(found inet)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT DISTINCT a.ip FROM machine_port_names n
 CROSS JOIN LATERAL (SELECT NULL::text AS team UNION ALL SELECT b.team_id FROM team_resource_bindings b
  WHERE b.resource_kind = 'machine' AND b.resource_id = n.machine_id AND b.active) t
 CROSS JOIN LATERAL service_open_addresses(viewer, t.team, n.id, NULL, ARRAY(SELECT h.ip FROM machine_subnet_hosts h WHERE h.service_id = n.id)) a(ip)
 WHERE n.id = service AND n.kind = 'subnet';
END
$$;
-- +goose StatementEnd

-- 1109's, for a connection to one address of a subnet too. A session is for a port of the service: what it connects to is asked
-- again with the address (nativeprivateaccess networkCurrent).
DROP FUNCTION paperboat.machine_lan_service_authorities(text, text, text, integer);
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_lan_service_authorities(actor text, machine text, service text, port integer, lan_address text DEFAULT NULL)
    RETURNS TABLE(source_kind text, source_id text, source_generation bigint, team_id text)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH host AS (
 SELECT m.id, m.user_id, m.owner_team_id, n.id AS service_id FROM machine_port_names n
 JOIN user_machines m ON m.id = n.machine_id JOIN users owner ON owner.id = m.user_id AND owner.status = 'active'
 WHERE n.id = service AND m.id = machine AND n.kind <> 'port'
 AND machine_lan_service_authorities.port BETWEEN 1 AND 65535
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('pending', 'revoked', 'deleted') AND m.seat_state = 'occupied'
 AND EXISTS(SELECT 1 FROM users u WHERE u.id = actor AND u.status = 'active')
 )
 SELECT 'lan_service'::text, h.service_id, 1::bigint, NULL::text FROM host h
 WHERE h.owner_team_id IS NULL AND h.user_id = actor AND service_reach_allowed(actor, NULL, h.service_id, machine_lan_service_authorities.port, lan_address)
 UNION ALL
 SELECT 'lan_service', h.service_id, 1, b.team_id FROM host h
 JOIN team_resource_bindings b ON b.resource_kind = 'machine' AND b.resource_id = h.id AND b.active
 WHERE service_reach_allowed(actor, b.team_id, h.service_id, machine_lan_service_authorities.port, lan_address);
$$;
-- +goose StatementEnd

-- 602's, for one address of a subnet too (NULL: any).
DROP FUNCTION paperboat.api_token_scope_allows_service(text, text, integer);
-- +goose StatementBegin
CREATE FUNCTION paperboat.api_token_scope_allows_service(token text, service text, port integer, lan_address text DEFAULT NULL) RETURNS boolean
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
     AND ((r.target_kind = 'service' AND r.target_id = n.id
       AND (lan_address IS NULL OR r.service_range IS NULL OR lan_address::inet <<= r.service_range::inet)) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
       OR r.target_kind = 'all_services'))));
$$;
-- +goose StatementEnd

-- 1151's, without the hosts actor may not reach, unless they manage the machine or the workspace, or token does not cover.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.subnet_devices(service text, actor text, in_team boolean, admin boolean, token text)
    RETURNS TABLE(ip inet, address inet, ports text, name text, checked_at timestamptz, last_seen timestamptz, service_id text, ports_more boolean)
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT h.ip, h.address, coalesce(h.ports, ''), coalesce(nullif(h.name, ''), h.label), h.ports_check_requested_at, h.gone_at, '', h.ports_more
  FROM machine_port_names s JOIN machine_subnet_hosts h ON h.service_id = s.id
  WHERE s.id = service AND NOT EXISTS (SELECT 1 FROM machine_port_names p WHERE p.machine_id = s.machine_id AND p.kind = 'host' AND p.target = host(h.ip)
    AND coalesce(p.network = s.network, true))
   AND (NOT in_team OR admin OR machine_management_allowed(actor, s.machine_id) OR h.ip IN (SELECT v.found FROM viewer_subnet_hosts(actor, service) v))
   AND (token IS NULL OR api_token_scope_allows_service(token, s.id, NULL, host(h.ip)))
 UNION ALL
 SELECT p.target::inet, p.address, coalesce(p.ports, ''), p.name, p.ports_check_requested_at, p.gone_at, p.id, p.ports_more
  FROM machine_port_names s JOIN machine_port_names p ON p.machine_id = s.machine_id AND p.kind = 'host'
  WHERE s.id = service AND s.kind = 'subnet' AND p.address IS NOT NULL AND coalesce(p.network = s.network, true)
   AND CASE WHEN p.target ~ '^[0-9.]+$|:' THEN p.target::inet <<= s.target::inet ELSE false END
   AND (NOT in_team OR admin OR machine_management_allowed(actor, p.machine_id) OR viewer_reaches_service(actor, p.id))
   AND (token IS NULL OR api_token_scope_sees_item(token, 'service', p.id))
$$;
-- +goose StatementEnd

-- 602's, for one address of a subnet too (NULL: any).
DROP FUNCTION paperboat.recipe_reach_allows_service(text, text, integer);
-- +goose StatementBegin
CREATE FUNCTION paperboat.recipe_reach_allows_service(recipe text, service text, port integer, lan_address text DEFAULT NULL) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT EXISTS (
  SELECT 1 FROM recipes t
  JOIN recipe_reach_rules r ON r.recipe_id = t.id
  JOIN machine_port_names n ON n.id = service
  WHERE t.id = recipe AND t.revoked_at IS NULL AND r.action = 'private_access'
   AND (recipe_reach_allows_service.port IS NULL OR r.ports @> recipe_reach_allows_service.port)
   AND ((r.target_kind = 'service' AND r.target_id = n.id
       AND (lan_address IS NULL OR r.service_range IS NULL OR lan_address::inet <<= r.service_range::inet)) OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id)
     OR r.target_kind = 'all_services'));
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
