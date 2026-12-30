-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The ports a machine's own policy takes from actor there ('' is everybody) in one place: a deny of every port turns the
-- action off (machine_policy_denies, 590), and Machine access shows one of only some ports.
-- +goose StatementBegin
CREATE FUNCTION paperboat.machine_policy_denied_ports(actor text, machine text, capability text)
 RETURNS int4multirange
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT coalesce(range_agg(r.ports), '{}')
  FROM user_machines m
  -- two indexed lookups (workspace_policies_owner / team_id), not one CASE join no index serves
  JOIN LATERAL (SELECT w.id FROM workspace_policies w WHERE m.owner_team_id IS NULL AND w.owner_account = m.user_id
   UNION ALL SELECT w.id FROM workspace_policies w WHERE w.team_id = m.owner_team_id) p ON true
  JOIN workspace_policy_rules r ON r.policy_id = p.id AND r.action = capability AND r.deny
  WHERE m.id = machine
   AND (r.subject_kind = 'all' OR (m.owner_team_id IS NULL AND actor = m.user_id AND ((r.subject_kind = 'role' AND r.subject_id IN ('owner', 'admin', 'member'))
     OR (r.subject_kind = 'account' AND r.subject_id = actor)
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.group_name = r.subject_id AND g.account_id = actor)))))
   AND (r.target_kind = 'all_machines'
     OR (r.target_kind = 'machine' AND r.target_id = m.id)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = p.id AND tg.tag = r.target_id AND tg.machine_id = m.id))));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_policy_denies(actor text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN paperboat.machine_policy_denied_ports(actor, machine, capability) @> int4range(1, 65536);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_policy_denies_port(actor text, machine text, capability text, port integer)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN paperboat.machine_policy_denied_ports(actor, machine, capability) @> port;
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
