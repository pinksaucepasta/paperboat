-- +goose Up
-- 590's function, asking for the machine's active shares only. The answer is the same: team_machine_bound_for, which
-- team_machine_capability_allowed asks first, takes no other. Without it no index fitted, and every call walked the primary key
-- of all teams' shares: 5 ms at 60,000 of them, up to seven times for each machine of a list, growing with every customer.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_capability_allowed(actor text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) AND (
  (EXISTS(SELECT 1 FROM user_machines WHERE id=machine AND user_id=actor AND owner_team_id IS NULL AND revoked_at IS NULL AND deleted_at IS NULL)
   -- the owner's personal policy is the home policy: no deny rule for the action there, no deny lookup (lists call this per row)
   AND NOT (EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
     WHERE w.owner_account = actor) AND machine_policy_denies(actor, machine, capability)))
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=machine AND b.active AND team_machine_capability_allowed(actor,b.team_id,machine,capability))
 ));
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_capability_allowed(actor text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) AND (
  (EXISTS(SELECT 1 FROM user_machines WHERE id=machine AND user_id=actor AND owner_team_id IS NULL AND revoked_at IS NULL AND deleted_at IS NULL)
   -- the owner's personal policy is the home policy: no deny rule for the action there, no deny lookup (lists call this per row)
   AND NOT (EXISTS(SELECT 1 FROM workspace_policies w JOIN workspace_policy_rules r ON r.policy_id = w.id AND r.action = capability AND r.deny
     WHERE w.owner_account = actor) AND machine_policy_denies(actor, machine, capability)))
  OR EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=machine AND team_machine_capability_allowed(actor,b.team_id,machine,capability))
 ));
END
$function$;
-- +goose StatementEnd
