-- +goose Up
SET LOCAL lock_timeout = '5s';
-- What a team's policy gives actor on a machine and what it denies them, in one read: workspace_policy_rule_ports (590) is
-- the one less the other, and Machine access shows a deny of only some ports. actor '' is everybody in the team.
-- +goose StatementBegin
CREATE FUNCTION paperboat.workspace_policy_port_rules(actor text, team text, machine text, capability text, OUT given int4multirange, OUT denied int4multirange)
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 WITH p AS (SELECT id FROM workspace_policies WHERE team_id = team),
 actor_role AS (
  SELECT CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM teams t JOIN team_members member USING (team_id)
  WHERE t.team_id = team AND member.account_id = actor AND member.active
  UNION ALL SELECT '' WHERE actor = ''
 ), targeted AS (
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'machine' AND r.target_id = machine
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'all_machines'
  UNION ALL
  SELECT r.* FROM workspace_policy_rules r JOIN p ON r.policy_id = p.id
  WHERE r.action = capability AND r.target_kind = 'tag'
   AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = machine)
 ), matching AS (
  SELECT r.deny, r.ports FROM targeted r CROSS JOIN actor_role a
  WHERE r.subject_kind = 'all'
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor))
 )
 SELECT coalesce(range_agg(ports) FILTER (WHERE NOT deny), '{}'), coalesce(range_agg(ports) FILTER (WHERE deny), '{}')
 INTO given, denied FROM matching;
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_policy_rule_ports(actor text, team text, machine text, capability text)
 RETURNS int4multirange
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN (SELECT CASE WHEN actor = '' OR machine_policy_denies(actor, machine, capability) THEN '{}'::int4multirange
  ELSE (SELECT r.given - r.denied FROM workspace_policy_port_rules(actor, team, machine, capability) r) END);
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
