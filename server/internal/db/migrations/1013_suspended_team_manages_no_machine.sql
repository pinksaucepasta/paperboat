-- +goose Up
-- User decision 2026-12-24: the owner and admins of a suspended team manage nothing on its machines. 590's function with that
-- one condition more, so every caller refuses it.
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
  (m.owner_team_id IS NULL AND m.user_id=actor) OR EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND NOT t.suspended AND member.account_id=actor AND member.active AND (t.owner_account=actor OR member.role='admin'))
 )));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The way out stays open: who may remove, disconnect or replace a machine, also while its team is suspended.
CREATE FUNCTION paperboat.machine_removal_allowed(actor text, machine text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM user_machines m WHERE m.id=machine AND m.deleted_at IS NULL AND (
  (m.owner_team_id IS NULL AND m.user_id=actor) OR EXISTS(SELECT 1 FROM teams t JOIN team_members member USING(team_id) WHERE t.team_id=m.owner_team_id AND t.deleted_at IS NULL AND member.account_id=actor AND member.active AND (t.owner_account=actor OR member.role='admin'))
 )));
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
