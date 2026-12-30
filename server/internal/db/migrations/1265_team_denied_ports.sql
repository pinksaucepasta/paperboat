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

-- The ports of a machine that a team's denies on its services close to actor ('' is everybody in the team): the port services
-- of service_denies (1285), all of them at once, for Machine access to show. What enforces them stays service_denies.
-- +goose StatementBegin
CREATE FUNCTION paperboat.workspace_policy_service_denied_ports(actor text, team text, machine text)
 RETURNS int4multirange
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (WITH p AS (
  SELECT w.id, CASE WHEN t.owner_account = actor THEN 'owner' ELSE member.role END AS role
  FROM workspace_policies w JOIN teams t USING (team_id)
  LEFT JOIN team_members member ON member.team_id = t.team_id AND member.account_id = actor AND member.active
  WHERE w.team_id = team AND (actor = '' OR member.account_id IS NOT NULL)
 ), r AS (
  SELECT r.* FROM p JOIN workspace_policy_rules r ON r.policy_id = p.id
  WHERE r.action = 'private_access' AND r.deny AND r.target_kind IN ('service', 'machine_services', 'all_services')
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'role' AND (r.subject_id = 'member' OR r.subject_id = p.role OR (r.subject_id = 'admin' AND p.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = r.policy_id AND g.group_name = r.subject_id AND g.account_id = actor)))
 ), closed AS (
  -- where the service is now, else what it was
  SELECT coalesce(n.port, r.service_port) AS port, r.ports FROM r LEFT JOIN machine_port_names n ON n.id = r.target_id
  WHERE r.target_kind = 'service' AND r.service_machine = machine AND r.service_range IS NULL AND coalesce(n.kind, r.service_kind) = 'port'
  UNION ALL
  SELECT n.port, r.ports FROM r JOIN machine_port_names n ON n.machine_id = machine AND n.owner_team_id = team AND n.scope = 'machine' AND n.kind = 'port'
  WHERE r.target_kind = 'all_services' OR (r.target_kind = 'machine_services' AND r.target_id = machine)
 )
 SELECT coalesce(range_agg(int4range(port, port, '[]')), '{}') FROM closed WHERE ports @> port);
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
