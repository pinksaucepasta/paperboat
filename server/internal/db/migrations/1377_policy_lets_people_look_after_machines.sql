-- +goose Up
-- The policy action machine_manage: people who are no admins look after machines their team owns.
SET LOCAL lock_timeout = '5s';

-- Who may look after a machine: who manages it, and on a team's machine whom that team's policy allows machine_manage. What
-- gives somebody access asks machine_management_allowed, never this.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_upkeep_allowed(actor text, machine text) RETURNS boolean
    LANGUAGE plpgsql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    SET plan_cache_mode TO 'force_generic_plan'
    AS $$
#variable_conflict use_column
BEGIN
 RETURN machine_management_allowed(actor, machine) OR coalesce((SELECT team_machine_bound_for(actor, t.team_id, m.id)
   AND NOT isempty(workspace_policy_rule_ports(actor, t.team_id, m.id, 'machine_manage'))
  FROM user_machines m JOIN teams t ON t.team_id = m.owner_team_id AND NOT t.suspended WHERE m.id = machine
   -- Most teams have no such rule: lists ask for every machine.
   AND EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = 'machine_manage' AND NOT r.deny
    WHERE w.team_id = m.owner_team_id)), false);
END
$$;
-- +goose StatementEnd

-- 1016's: the machine also takes an update approved by somebody the policy still lets look after it, while the team's plan
-- runs. It asks no sign-in.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_approval_stands(actor text, machine text) RETURNS boolean
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 SELECT (machine_removal_allowed(actor, machine) OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id = machine AND m.deleted_at IS NULL AND m.owner_team_id IS NOT NULL
   AND team_paid_entitled(m.owner_team_id) AND NOT isempty(workspace_policy_rule_ports(actor, m.owner_team_id, m.id, 'machine_manage'))))
  AND NOT EXISTS(SELECT 1 FROM user_machines m JOIN teams t ON t.team_id = m.owner_team_id WHERE m.id = machine AND t.suspended)
$$;
-- +goose StatementEnd

-- 613's, with who looks after the machine.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_details_visible(actor text, machine text) RETURNS boolean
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
  OR machine_upkeep_allowed(actor, machine)
  OR EXISTS(SELECT 1 FROM unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage']) cap
   WHERE machine_capability_allowed(actor, machine, cap)));
END
$$;
-- +goose StatementEnd

-- 1285's, with machine_manage: they are told when the machine changes.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_audience(team text, machine text) RETURNS SETOF text
    LANGUAGE sql STABLE
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
 WITH p AS (SELECT id, allow_private_access FROM workspace_policies WHERE team_id = team),
 caps(action) AS (SELECT unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access','exit_node','inspect','replay','recording_view','machine_manage'])),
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

-- +goose Down
-- Forward only (zero users).
SELECT 1;
