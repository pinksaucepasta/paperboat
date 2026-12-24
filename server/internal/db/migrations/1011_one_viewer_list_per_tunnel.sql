-- +paperboat post-deploy
-- contract-after: 533
-- +goose Up
-- User decision 2026-12-24: people are chosen for a tunnel, never for a hostname. One row for each tunnel: every web route
-- reads it, so a route made later never lets in more people than the tunnel says. A TCP, UDP or TLS route has no list.
SET LOCAL lock_timeout = '5s';
CREATE OR REPLACE VIEW paperboat.current_tunnel_route_viewer_policy AS
  SELECT
    r.id AS route_id,
    CASE
      WHEN p.audience IS NOT NULL AND t.access_mode <> 'public' THEN 'private'
      ELSE t.access_mode
    END::text AS effective_access_mode,
    COALESCE(p.generation, t.access_generation)::bigint AS viewer_policy_generation
  FROM paperboat.tunnel_routes r
  JOIN paperboat.tunnels t ON t.id = r.tunnel_id
  LEFT JOIN paperboat.browser_viewer_policies p
    ON p.resource_kind = 'tunnel'
   AND p.resource_id = t.id
   AND p.owner_account_id = t.account_id
   AND r.protocol = 'http';

-- +goose StatementBegin
-- 612's rule, on the tunnel's list.
CREATE OR REPLACE FUNCTION paperboat.public_link_limited(wanted_kind text, wanted_id text, wanted_route text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN EXISTS(SELECT 1 FROM browser_viewer_policies v
  WHERE v.resource_kind=wanted_kind AND v.resource_id=wanted_id AND v.owner_account_id=wanted_account
   AND v.audience<>'public'
   AND EXISTS(SELECT 1 FROM tunnel_routes r WHERE r.id=wanted_route AND r.tunnel_id=wanted_id AND r.protocol='http')
   AND NOT (v.audience='owner' AND workspace_navigation_gated(wanted_kind,wanted_id,wanted_account,wanted_team)));
END
$function$;
-- +goose StatementEnd

-- The old key and the index on route_id go with the column.
ALTER TABLE paperboat.browser_viewer_policies DROP COLUMN route_id;
ALTER TABLE paperboat.browser_viewer_policies ADD CONSTRAINT browser_viewer_policies_pkey PRIMARY KEY (resource_kind, resource_id);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
