-- +goose Up
-- The policy action public_tunnel: a deny takes the right to open a tunnel on a machine to everyone, and stops the public
-- tunnels already running there. It counts in the policy of the workspace the tunnel is in, and in the personal policy of
-- the machine's owner.
SET LOCAL lock_timeout = '5s';

-- Whether a deny of team's policy on capability covers actor on machine. '' asks whether it covers every member.
-- +goose StatementBegin
CREATE FUNCTION paperboat.workspace_rule_denies(actor text, team text, machine text, capability text) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(
  SELECT 1 FROM workspace_policies w
  JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = $4 AND r.deny
  JOIN teams t ON t.team_id = w.team_id
  LEFT JOIN team_members p ON p.team_id = t.team_id AND p.account_id = $1 AND p.active
  CROSS JOIN LATERAL (SELECT CASE WHEN t.owner_account = $1 THEN 'owner' ELSE p.role END AS role) a
  WHERE w.team_id = $2
   AND (r.subject_kind = 'all' OR (r.subject_kind = 'account' AND r.subject_id = $1)
     OR (r.subject_kind = 'role' AND $1 = '' AND r.subject_id = 'member')
     OR (r.subject_kind = 'role' AND a.role IS NOT NULL AND (r.subject_id = 'member' OR r.subject_id = a.role OR (r.subject_id = 'admin' AND a.role = 'owner')))
     OR (r.subject_kind = 'group' AND EXISTS(SELECT 1 FROM workspace_policy_groups g WHERE g.policy_id = w.id AND g.group_name = r.subject_id AND g.account_id = $1)))
   AND (r.target_kind = 'all_machines' OR (r.target_kind = 'machine' AND r.target_id = $3)
     OR (r.target_kind = 'tag' AND EXISTS(SELECT 1 FROM workspace_policy_tags tg WHERE tg.policy_id = w.id AND tg.tag = r.target_id AND tg.machine_id = $3)))));
END
$function$;
-- +goose StatementEnd

-- Whether a rule keeps actor from opening a tunnel of team (NULL: Personal) on machine to everyone.
-- +goose StatementBegin
CREATE FUNCTION paperboat.tunnel_public_denied(actor text, team text, machine text) RETURNS boolean
 LANGUAGE plpgsql STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT machine_policy_denies($1, $3, 'public_tunnel') OR ($2 IS NOT NULL AND workspace_rule_denies($1, $2, $3, 'public_tunnel')));
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
