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
 RETURN (SELECT coalesce(range_agg(r.ports), '{}'::int4multirange) FROM workspace_policy_rules r
  WHERE r.policy_id = policy AND r.action = 'private_access' AND r.deny = want_deny
   AND ((r.target_kind = 'service' AND ((r.target_id = service AND (r.service_range IS NULL OR lan_address::inet <<= r.service_range::inet)) OR (want_deny AND r.service_machine = machine AND EXISTS(SELECT 1 FROM machine_port_names n
      LEFT JOIN machine_port_names named ON named.id = r.target_id -- where the service is now, else what it was
      WHERE n.id = service AND service_target_closes(service_range_kind(r.service_range, coalesce(named.kind, r.service_kind)),
       coalesce(r.service_range, named.target, r.service_target), coalesce(named.port, r.service_port),
       service_range_kind(lan_address, n.kind), coalesce(lan_address, n.target), n.port))))) OR (r.target_kind = 'machine_services' AND r.target_id = machine)
     OR r.target_kind = 'all_services')
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = actor_role OR (r.subject_id = 'admin' AND actor_role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = policy AND g.group_name = r.subject_id
      AND g.account_id = actor))));
END
$$;
-- +goose StatementEnd

-- 602's, with the addresses of a subnet a deny names.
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
   AND (coalesce(n.kind, r.service_kind) <> 'port' OR coalesce(n.port, r.service_port) = service_denies.port)
 UNION ALL
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND n.scope = 'machine'
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND (n.kind <> 'port' OR n.port = service_denies.port);
END
$$;
-- +goose StatementEnd

-- 602's service_reach_allowed for every address of the service (lan_address NULL) or of lan_address.
-- +goose StatementBegin
CREATE FUNCTION paperboat.service_address_allowed(actor text, team text, service text, port integer, lan_address text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(service_address_allowed.port BETWEEN 1 AND 65535, true) AND EXISTS(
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
  CROSS JOIN LATERAL (SELECT service_policy_ports(actor, p.policy, p.role, n.id, m.id, true, lan_address) AS denied,
   service_policy_ports(actor, p.policy, p.role, n.id, m.id, false, lan_address) AS allowed) x
  WHERE n.id = service AND n.scope = 'machine'
   AND (n.kind <> 'port' OR NOT EXISTS(SELECT 1 FROM service_denies(actor, team, m.id, n.port) d WHERE d.kind = 'port'))
   -- machine_port_names has a port column: the parameter is named in full
   AND NOT x.denied @> CASE WHEN service_address_allowed.port IS NULL THEN int4range(1, 65536)
    ELSE int4range(service_address_allowed.port, service_address_allowed.port, '[]') END
   AND ((n.kind <> 'port' AND n.created_by = actor)
     OR (p.open AND CASE WHEN service_address_allowed.port IS NULL THEN NOT isempty(x.allowed - x.denied)
      ELSE x.allowed @> service_address_allowed.port END))));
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
 RETURN service_address_allowed(actor, team, service, port, lan_address) OR (lan_address IS NULL AND EXISTS(
  SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id
  WHERE CASE WHEN service_reach_allowed.team IS NULL THEN w.owner_account = service_reach_allowed.actor ELSE w.team_id = service_reach_allowed.team END
   AND r.action = 'private_access' AND NOT r.deny AND r.target_kind = 'service' AND r.target_id = service_reach_allowed.service AND r.service_range IS NOT NULL
   AND service_address_allowed(service_reach_allowed.actor, service_reach_allowed.team, service_reach_allowed.service, service_reach_allowed.port, r.service_range)));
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

-- The found hosts of a published subnet that viewer may reach on at least one port. Only those in a range a rule names are
-- asked for one by one: the others are reached exactly when the whole subnet is.
-- +goose StatementBegin
CREATE FUNCTION paperboat.viewer_subnet_hosts(viewer text, service text) RETURNS TABLE(found inet)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY WITH w AS MATERIALIZED (
  SELECT t.team, service_address_allowed(viewer, t.team, n.id, NULL, NULL) AS whole,
   ARRAY(SELECT DISTINCT r.service_range::inet FROM workspace_policies p JOIN workspace_policy_rules r ON r.policy_id = p.id
    WHERE CASE WHEN t.team IS NULL THEN p.owner_account = viewer ELSE p.team_id = t.team END
     AND r.service_machine = n.machine_id AND r.service_range IS NOT NULL) AS ranges
  FROM machine_port_names n CROSS JOIN LATERAL (SELECT NULL::text AS team UNION ALL SELECT b.team_id FROM team_resource_bindings b
   WHERE b.resource_kind = 'machine' AND b.resource_id = n.machine_id AND b.active) t
  WHERE n.id = service AND n.kind = 'subnet'
 )
 SELECT DISTINCT h.ip FROM w JOIN machine_subnet_hosts h ON h.service_id = service
  WHERE CASE WHEN EXISTS(SELECT 1 FROM unnest(w.ranges) named(net) WHERE h.ip <<= named.net)
   THEN service_address_allowed(viewer, w.team, service, NULL, host(h.ip)) ELSE w.whole END;
END
$$;
-- +goose StatementEnd

-- 602's, for a connection to one address of a subnet too. A session is for a port of the service: what it connects to is asked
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
 WHERE n.id = service AND m.id = machine AND n.kind IN ('host', 'subnet')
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
