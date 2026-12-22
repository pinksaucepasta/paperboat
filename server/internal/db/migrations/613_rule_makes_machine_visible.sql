-- +goose Up
-- Whoever a rule lets reach anything on a team machine sees that machine (as in Tailscale's device list): a port, one
-- published service, the exit node, inspecting, or replaying recordings, not only the six machine actions the machine
-- list knew. Without it such a rule did nothing: pb and the console did not know the machine.
SET lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);

-- What besides the six machine actions makes the machine visible to actor in team.
-- +goose StatementBegin
CREATE FUNCTION paperboat.team_machine_reached(actor text, team text, machine text) RETURNS boolean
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
  OR EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.scope = 'machine' AND service_reach_allowed(actor, team, n.id, NULL))));
END
$$;
-- +goose StatementEnd

-- Whether actor sees the machine's details (system, folders, versions, tags, addresses): its owner, who manages it, who
-- runs a workspace it is in, and whoever may do one of the six machine actions on it. Anyone else who sees the machine
-- sees its name and what a rule lets them use.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_details_visible(actor text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.owner_team_id IS NULL AND m.user_id = actor)
  OR EXISTS(SELECT 1 FROM team_resource_bindings b JOIN teams t ON t.team_id = b.team_id
   JOIN team_members member ON member.team_id = b.team_id AND member.account_id = actor AND member.active
   WHERE b.resource_kind = 'machine' AND b.resource_id = machine AND b.active AND (t.owner_account = actor OR member.role = 'admin')
    AND team_machine_bound_for(actor, b.team_id, machine))
  OR machine_management_allowed(actor, machine)
  OR EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage']) cap
   WHERE machine_capability_allowed(actor, machine, cap)));
END
$$;
-- +goose StatementEnd

-- The accounts told when the machine changes: the same rules, and those on its services.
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
   OR r.target_kind IN ('service', 'all_services') AND EXISTS(SELECT 1 FROM machine_port_names n WHERE n.machine_id = machine AND n.scope = 'machine'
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

-- The machines told when it changes: 583's, with the accounts of workspace_policy_audience.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_audience(wanted_machine text) RETURNS text[]
    LANGUAGE sql STABLE AS $$
 SELECT coalesce(array_agg(DISTINCT audience.id), '{}'::text[]) FROM (
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.user_machines peer ON peer.user_id = own.user_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine AND (own.owner_team_id IS NULL OR peer.id = own.id)
  UNION
  SELECT peer.id FROM paperboat.user_machines own
   JOIN paperboat.team_members member ON member.team_id = own.owner_team_id AND member.active
   JOIN paperboat.user_machines peer ON peer.user_id = member.account_id AND peer.deleted_at IS NULL
   WHERE own.id = wanted_machine AND own.owner_team_id IS NOT NULL
  UNION
  SELECT peer.id FROM paperboat.team_resource_bindings b
   CROSS JOIN LATERAL paperboat.workspace_policy_audience(b.team_id, wanted_machine) AS allowed(account_id)
   JOIN paperboat.user_machines peer ON peer.user_id = allowed.account_id AND peer.deleted_at IS NULL
   WHERE b.resource_kind = 'machine' AND b.resource_id = wanted_machine AND b.active
 ) audience
$$;
-- +goose StatementEnd

-- A deny names a service only to who published it or manages its machine: to anyone else it is a name they cannot reach.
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
  ) p JOIN machine_port_names n ON n.machine_id = p.machine_id AND n.scope = 'machine' AND n.kind <> 'port'
  WHERE EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = p.policy AND r.action = 'private_access' AND r.deny)
   AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, true))
   AND (n.created_by = viewer OR (p.open AND machine_management_allowed(viewer, n.machine_id)
    AND NOT isempty(service_policy_ports(viewer, p.policy, p.role, n.id, n.machine_id, false)))) AND NOT viewer_reaches_service(viewer, n.id);
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
