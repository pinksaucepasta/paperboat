-- +goose Up
-- Which server runs this installation: the core alone ('core', no billing, so every workspace has everything) or the full one with
-- server/ee ('full', plans apply). The server writes it when it starts (app.claimEdition). No row means plans apply.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.installation_edition (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 edition text NOT NULL CHECK (edition IN ('core','full'))
);
-- Every database in use before this migration belongs to the full server.
INSERT INTO paperboat.installation_edition(edition) SELECT 'full' WHERE EXISTS(SELECT 1 FROM paperboat.users);

-- The bodies of migration 590 with one more branch each, asked last: a workspace that has a plan never reads the table.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.team_paid_entitled(team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM billing_workspaces w JOIN teams t ON t.team_id=w.team_id
 WHERE w.team_id=team AND w.user_id IS NULL AND NOT t.suspended AND t.deleted_at IS NULL
 AND w.period_start<=now() AND now()<billing_workspace_paid_until(w))
 OR EXISTS(SELECT 1 FROM installation_edition e JOIN teams t ON t.team_id=team
 WHERE e.edition='core' AND NOT t.suspended AND t.deleted_at IS NULL));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_navigation_gated(wanted_kind text, wanted_id text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT wanted_team IS NULL
  -- Only Paperboat-managed edges: a publication placed on the owner's own self-hosted edge is exempt on any plan.
  AND NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements sp WHERE sp.resource_kind=wanted_kind AND sp.resource_id=wanted_id)
  AND coalesce((SELECT w.product_code FROM paperboat.billing_workspaces w
   WHERE w.user_id=wanted_account AND w.team_id IS NULL AND paperboat.billing_workspace_paid_until(w)>now()),'') NOT LIKE 'pro-%'
  AND NOT EXISTS(SELECT 1 FROM paperboat.billing_workspace_grants g WHERE g.workspace_id='personal:'||wanted_account
   AND g.kind='public_browser' AND g.revoked_at IS NULL AND (g.ends_at IS NULL OR g.ends_at>now()))
  AND paperboat.workspace_edge_mode(wanted_account,NULL) IS DISTINCT FROM 'self-hosted-only'
  AND NOT EXISTS(SELECT 1 FROM paperboat.installation_edition e WHERE e.edition='core'));
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
