-- +goose Up
-- Coordinator decision 2026-12-25: a person manages a team's machine, or publishes a team's tunnel from their own, only
-- while that team's single sign-on lets them in, also when the request names no workspace. 1013's and 590's functions
-- with that one condition more (team_member_sso_ok). The way out, machine_removal_allowed, does not ask.
-- What already runs goes on when somebody's sign-in runs out: the edge and the machine ask workspace_tunnel_stands.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_management_allowed(actor text, machine text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=machine AND m.deleted_at IS NULL AND (
  (m.owner_team_id IS NULL AND m.user_id=actor) OR EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active AND (t.owner_account=actor OR member.role='admin')
   AND team_member_sso_ok(t.team_id,actor))
 )));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_publisher_host_capability_allowed(actor text, team text, machine text, capability text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT capability=ANY(ARRAY['preview_manage','tunnel_manage'])
 AND EXISTS(SELECT 1 FROM users WHERE id=actor AND status='active') AND NOT machine_policy_denies(actor, machine, capability) AND CASE WHEN team IS NULL THEN EXISTS(
  SELECT 1 FROM user_machines m WHERE m.id=machine AND m.user_id=actor AND m.owner_team_id IS NULL
   AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 ) ELSE EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) JOIN user_machines m ON m.id=machine
 WHERE t.team_id=team AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active
 AND team_member_sso_ok(t.team_id,actor)
 AND ((m.user_id=actor AND m.owner_team_id IS NULL AND m.deleted_at IS NULL AND m.revoked_at IS NULL)
 OR team_machine_capability_allowed(actor,team,machine,capability))) END);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Whether a team's tunnel may go on running: workspace_tunnel_management_allowed for its maker, without the sign-in.
CREATE FUNCTION paperboat.workspace_tunnel_stands(maker text, team text, tunnel text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT CASE WHEN $2 IS NULL THEN workspace_tunnel_management_allowed($1,NULL,$3) ELSE EXISTS(
  SELECT 1 FROM tunnels x JOIN user_machines m ON m.id=x.created_by_host_id AND m.deleted_at IS NULL AND m.revoked_at IS NULL
  JOIN teams t ON t.team_id=$2 AND t.deleted_at IS NULL AND NOT t.suspended
  JOIN team_members member ON member.team_id=t.team_id AND member.account_id=$1 AND member.active
  WHERE x.id=$3 AND EXISTS(SELECT 1 FROM users u WHERE u.id=$1 AND u.status='active')
   AND NOT machine_policy_denies($1,m.id,'tunnel_manage')
   AND workspace_tunnel_management_decision($1,$2,x.id,x.account_id,x.owner_team_id,x.access_mode,m.user_id,m.owner_team_id,m.configured_capabilities,
    (m.user_id=$1 AND m.owner_team_id IS NULL) OR (team_paid_entitled($2)
     AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=$2 AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active
      AND (m.owner_team_id=$2 OR (m.owner_team_id IS NULL AND b.owner_account=m.user_id)))
     AND NOT isempty(workspace_policy_ports($1,$2,m.id,'tunnel_manage'))))) END);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Whether a machine may take an update that actor approved for it: a team's owner or admin still, its team not suspended.
-- The machine asks, so no sign-in.
CREATE FUNCTION paperboat.machine_approval_stands(actor text, machine text)
 RETURNS boolean
 LANGUAGE sql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
AS $$ SELECT machine_removal_allowed(actor,machine)
 AND NOT EXISTS(SELECT 1 FROM user_machines m JOIN teams t ON t.team_id=m.owner_team_id WHERE m.id=machine AND t.suspended) $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
