-- +goose Up
-- A LAN host may have a name of the workspace (scope top_level, <name>.<domain>) instead of one under its machine. The scope
-- says only what the name looks like: the host stays a service of its machine, so every access rule, deny, token scope and
-- audience that covers the machine's services covers it too. A top-level port name stays a name only, as before. Networks
-- stay under their machine. 1106 validates the check.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
ALTER TABLE paperboat.machine_port_names DROP CONSTRAINT machine_port_names_kind_scope_check,
 ADD CONSTRAINT machine_port_names_kind_scope_check CHECK (kind = 'port' OR scope = 'machine' OR (kind = 'host' AND scope = 'top_level')) NOT VALID;

-- small-table
-- One name list per machine for everything a rule can name as service:<machine>/<name>.
CREATE UNIQUE INDEX machine_port_names_own ON paperboat.machine_port_names(machine_id, name) WHERE scope = 'machine' OR kind <> 'port';
DROP INDEX paperboat.machine_port_names_machine;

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
   AND (coalesce(n.kind, r.service_kind) <> 'port' OR coalesce(n.port, r.service_port) = service_denies.port)
 UNION ALL
 SELECT n.kind, n.target FROM r JOIN machine_port_names n ON n.machine_id = service_denies.machine AND (n.scope = 'machine' OR n.kind <> 'port')
  WHERE (r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = n.machine_id))
   AND (n.kind <> 'port' OR n.port = service_denies.port);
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
  CROSS JOIN LATERAL (SELECT service_policy_ports(actor, p.policy, p.role, n.id, m.id, true) AS denied,
   service_policy_ports(actor, p.policy, p.role, n.id, m.id, false) AS allowed) x
  WHERE n.id = service AND (n.scope = 'machine' OR n.kind <> 'port')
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.viewer_blocked_services(viewer text, machines text[]) RETURNS TABLE(machine text, name text)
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
  ) p JOIN machine_port_names n ON n.machine_id = p.machine_id AND n.kind <> 'port'
  WHERE EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = p.policy AND r.action = 'private_access' AND r.deny)
   AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, true))
   AND (n.created_by = viewer OR (p.open AND machine_management_allowed(viewer, n.machine_id)
    AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, false)))) AND NOT viewer_reaches_service(viewer, n.id);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_machine_reached(actor text, team text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT team_machine_bound_for(actor, team, machine) AND (
  EXISTS(SELECT 1 FROM unnest(ARRAY['private_access','inspect','replay','recording_view']) cap
   WHERE NOT isempty(workspace_policy_ports(actor, team, machine, cap)))
  OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.exit_node_offered AND team_exit_node_allowed(actor, team, m.id))
  OR EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND (n.scope = 'machine' OR n.kind <> 'port') AND service_reach_allowed(actor, team, n.id, NULL))));
END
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
   OR r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND (n.scope = 'machine' OR n.kind <> 'port')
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
       OR (r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND (n.scope = 'machine' OR n.kind <> 'port')
        AND (r.target_kind = 'all_services' OR n.id = r.target_id)))))));
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_scoped_service_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
 service paperboat.machine_port_names := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
 PERFORM paperboat.publish_account_topic(ARRAY[m.user_id], 'peer_network') FROM paperboat.user_machines m
 WHERE m.id = service.machine_id AND (service.scope = 'machine' OR service.kind <> 'port') AND EXISTS(
  SELECT 1 FROM paperboat.api_tokens t JOIN paperboat.api_token_scope_rules r ON r.token_id = t.id
  WHERE t.account_id = m.user_id AND t.revoked_at IS NULL AND t.expires_at > now()
   AND (r.target_kind = 'all_services' OR r.target_kind = 'service' AND r.target_id = service.id));
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- A machine that moves to another workspace leaves that workspace's names behind: its hosts are named under it again.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.move_service_addresses() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 UPDATE machine_port_names SET scope = 'machine', owner_account_id = NULL, owner_team_id = NULL
  WHERE machine_id = NEW.id AND scope = 'top_level' AND kind <> 'port';
 UPDATE machine_port_names p SET address = a.address
  FROM (SELECT o.id, row_number() OVER (ORDER BY o.id) AS n FROM machine_port_names o WHERE o.machine_id = NEW.id AND o.kind = 'host') o
  JOIN take_service_addresses(NEW.id, (SELECT count(*) FROM machine_port_names WHERE machine_id = NEW.id AND kind = 'host')::integer) a ON a.n = o.n
  WHERE p.id = o.id;
 UPDATE machine_subnet_hosts h SET address = a.address
  FROM (SELECT s.service_id, s.ip, row_number() OVER (ORDER BY s.service_id, s.ip) AS n FROM machine_subnet_hosts s
    JOIN machine_port_names p ON p.id = s.service_id WHERE p.machine_id = NEW.id) o
  JOIN take_service_addresses(NEW.id, (SELECT count(*) FROM machine_subnet_hosts s JOIN machine_port_names p ON p.id = s.service_id
    WHERE p.machine_id = NEW.id)::integer) a ON a.n = o.n
  WHERE h.service_id = o.service_id AND h.ip = o.ip;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
