-- +goose Up
-- An app on another device (kind host_port): one TCP port of a published host, or of a device in a published network, of the same
-- machine. It is a service of its own for the rules, for that one port only, and ends with what it stands on. Its name is unique
-- under its device (device_id), or under the machine for a device in a network (network_id). 1110 validates the checks.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.machine_port_names
 ADD COLUMN device_id text, ADD COLUMN network_id text,
 ADD CONSTRAINT machine_port_names_device_fkey FOREIGN KEY (device_id) REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE NOT VALID,
 ADD CONSTRAINT machine_port_names_network_fkey FOREIGN KEY (network_id) REFERENCES paperboat.machine_port_names(id) ON DELETE CASCADE NOT VALID,
 DROP CONSTRAINT machine_port_names_kind_check, DROP CONSTRAINT machine_port_names_kind_fields_check, DROP CONSTRAINT machine_port_names_kind_scope_check,
 ADD CONSTRAINT machine_port_names_kind_check CHECK (kind IN ('port', 'host', 'subnet', 'host_port')) NOT VALID,
 ADD CONSTRAINT machine_port_names_kind_fields_check CHECK ((kind IN ('port', 'host_port')) = (port IS NOT NULL)
  AND (kind = 'port') = (target IS NULL) AND (kind IN ('host', 'subnet') OR ports IS NULL)
  AND (kind = 'host' OR ports_check_requested_at IS NULL)
  AND num_nonnulls(device_id, network_id) = CASE WHEN kind = 'host_port' THEN 1 ELSE 0 END) NOT VALID,
 ADD CONSTRAINT machine_port_names_kind_scope_check CHECK (kind = 'port' OR scope = 'machine' OR (kind IN ('host', 'host_port') AND scope = 'top_level')) NOT VALID;

-- small-table
DROP INDEX paperboat.machine_port_names_own;
CREATE UNIQUE INDEX machine_port_names_own ON paperboat.machine_port_names(machine_id, coalesce(device_id, ''), name) WHERE machine_id IS NOT NULL;
CREATE INDEX machine_port_names_device ON paperboat.machine_port_names(device_id) WHERE device_id IS NOT NULL;
CREATE INDEX machine_port_names_network ON paperboat.machine_port_names(network_id) WHERE network_id IS NOT NULL;

DROP TRIGGER machine_port_names_revoke_lan_access ON paperboat.machine_port_names;
CREATE TRIGGER machine_port_names_revoke_lan_access AFTER DELETE ON paperboat.machine_port_names
    FOR EACH ROW WHEN (OLD.kind <> 'port') EXECUTE FUNCTION paperboat.revoke_ended_network_access();

-- A rule on such an app is about its port alone, so a deny on it closes that port of the target and no other.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_policy_ports(actor text, policy bigint, actor_role text, service text, machine text, want_deny boolean)
    RETURNS int4multirange
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(CASE WHEN r.service_kind = 'host_port' THEN r.ports * int4range(r.service_port, r.service_port, '[]') ELSE r.ports END), '{}'::int4multirange) FROM workspace_policy_rules r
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
 SELECT coalesce(n.kind, r.service_kind), coalesce(n.target, r.service_target) FROM r LEFT JOIN machine_port_names n ON n.id = r.target_id
  WHERE r.target_kind = 'service' AND r.service_machine = service_denies.machine
   AND coalesce(coalesce(n.port, r.service_port) = service_denies.port, true)
 UNION ALL
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND (n.scope = 'machine' OR n.kind <> 'port')
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND coalesce(n.port = service_denies.port, true);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.service_reach_allowed(actor text, team text, service text, port integer) RETURNS boolean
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
  CROSS JOIN LATERAL (SELECT CASE WHEN n.kind = 'host_port' THEN n.port ELSE service_reach_allowed.port END AS port) asked
  CROSS JOIN LATERAL (SELECT service_policy_ports(actor, p.policy, p.role, n.id, m.id, true) AS denied,
   service_policy_ports(actor, p.policy, p.role, n.id, m.id, false) AS allowed) x
  WHERE n.id = service AND (n.scope = 'machine' OR n.kind <> 'port')
   AND (n.kind <> 'host_port' OR coalesce(service_reach_allowed.port = n.port, true))
   AND (n.kind <> 'port' OR NOT EXISTS(SELECT 1 FROM service_denies(actor, team, m.id, n.port) d WHERE d.kind = 'port'))
   AND NOT x.denied @> CASE WHEN asked.port IS NULL THEN int4range(1, 65536)
    ELSE int4range(asked.port, asked.port, '[]') END
   AND ((n.kind <> 'port' AND n.created_by = actor)
     OR (p.open AND CASE WHEN asked.port IS NULL THEN NOT isempty(x.allowed - x.denied)
      ELSE x.allowed @> asked.port END))));
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.viewer_blocked_services(viewer text, machines text[]) RETURNS TABLE(machine text, name text)
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN QUERY SELECT DISTINCT n.machine_id, n.name || coalesce((SELECT '.' || d.name FROM machine_port_names d WHERE d.id = n.device_id), '') FROM (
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_lan_service_authorities(actor text, machine text, service text, port integer)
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
 WHERE h.owner_team_id IS NULL AND h.user_id = actor AND service_reach_allowed(actor, NULL, h.service_id, machine_lan_service_authorities.port)
 UNION ALL
 SELECT 'lan_service', h.service_id, 1, b.team_id FROM host h
 JOIN team_resource_bindings b ON b.resource_kind = 'machine' AND b.resource_id = h.id AND b.active
 WHERE service_reach_allowed(actor, b.team_id, h.service_id, machine_lan_service_authorities.port);
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
