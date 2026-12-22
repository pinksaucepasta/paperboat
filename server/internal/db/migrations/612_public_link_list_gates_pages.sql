-- +goose Up
-- User decision 2026-12-22, replacing the rule of 534 and 217: on a public link the list of people decides only who may
-- open it in a browser, on every plan. APIs, webhooks and other programs pass with or without a list. A private link
-- stays closed for everything. So a public HTTP route is always public at the edge, and public_link_limited names the
-- ones whose page loads sign in because their owner saved a list (workspace_navigation_gated stays the plan's own test).
SET LOCAL lock_timeout = '5s';
CREATE OR REPLACE VIEW paperboat.current_tunnel_route_viewer_policy AS
  SELECT
    r.id AS route_id,
    CASE
      WHEN r.protocol = 'http' AND p.audience IS NOT NULL AND t.access_mode <> 'public' THEN 'private'
      ELSE t.access_mode
    END::text AS effective_access_mode,
    COALESCE(p.generation, t.access_generation)::bigint AS viewer_policy_generation
  FROM paperboat.tunnel_routes r
  JOIN paperboat.tunnels t ON t.id = r.tunnel_id
  LEFT JOIN paperboat.browser_viewer_policies p
    ON p.resource_kind = 'tunnel'
   AND p.resource_id = t.id
   AND p.route_id = r.id
   AND p.owner_account_id = t.account_id;

-- +goose StatementBegin
-- Whether the owner of a public preview or HTTP tunnel route limited who may open it in a browser. On Free, a list
-- emptied again (audience 'owner') is the plan's own rule and limits nothing more.
CREATE FUNCTION paperboat.public_link_limited(wanted_kind text, wanted_id text, wanted_route text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN EXISTS(SELECT 1 FROM browser_viewer_policies v
  WHERE v.resource_kind=wanted_kind AND v.resource_id=wanted_id AND v.route_id=wanted_route AND v.owner_account_id=wanted_account
   AND v.audience<>'public'
   AND NOT (v.audience='owner' AND workspace_navigation_gated(wanted_kind,wanted_id,wanted_account,wanted_team)));
END
$function$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
