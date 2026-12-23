-- +goose Up
-- When a workspace's own edge stopped answering at its public address, from outside, while it still reports in (its IP changed and no
-- new one answers, or its ports were closed): NULL while it answers. Its region then shows no address and is down. Traffic that
-- reaches the edge another way is served as before. selfhost.RecheckIngress keeps it.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_tunnel_nodes ADD COLUMN public_ingress_failed_at timestamptz;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.own_region_ip_v1(wanted_kind text, wanted_id text, wanted_region text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6)) FROM paperboat.selfhost_pool_policies p
 JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
  AND (p.scope_kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,p.scope_id))
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.region=wanted_region
 WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id
  AND n.public_ingress_verified_at IS NOT NULL AND n.public_ingress_failed_at IS NULL AND coalesce(n.public_ingress_ipv4,n.public_ingress_ipv6) IS NOT NULL
 ORDER BY (n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds') IS TRUE DESC,
  n.public_ingress_ipv4 IS NULL,i.created_at,i.id LIMIT 1
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_entry_v1(wanted_tunnel text) RETURNS TABLE(id text, host text, name text, online boolean) LANGUAGE sql STABLE AS $$
 SELECT t.region,paperboat.tunnel_region_host_v1(t.kind,t.id,t.region,t.own,t.base),
  CASE WHEN t.own THEN coalesce((SELECT r.name FROM paperboat.own_tunnel_regions_v1(t.kind,t.id) r WHERE r.id=t.region),t.region)
   ELSE coalesce((SELECT o.display_name FROM paperboat.operator_regions o WHERE o.id=t.region),t.region) END,
  EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.region=t.region AND n.roles @> ARRAY['edge']::text[]
   AND n.state IN ('ready','draining') AND n.last_heartbeat_at>now()-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>now()) AND n.public_ingress_failed_at IS NULL
   AND CASE WHEN t.own THEN EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids)
      WHERE p.capability='tunnel' AND p.scope_kind=t.kind AND p.scope_id=t.id AND i.node_id=n.id AND i.state='active'
       AND (t.kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,t.id)))
     ELSE EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.operator_regions o ON o.id=m.region_id AND o.enabled
      WHERE m.node_id=n.id AND m.retired_at IS NULL) END)
 FROM (SELECT x.entry_region AS region,substring(x.stable_endpoint from position('.' in x.stable_endpoint)+1) AS base,s.kind,s.id,EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p
   WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=s.kind AND p.scope_id=s.id) AS own
  FROM paperboat.tunnels x CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(x.owner_team_id,x.account_id) AS id) s
  WHERE x.id=wanted_tunnel AND x.entry_region IS NOT NULL AND EXISTS (SELECT 1 FROM paperboat.tunnel_routes r
   WHERE r.tunnel_id=x.id AND r.protocol IN ('tcp','udp') AND (r.deleted_at IS NULL OR x.desired_state='deleted'))) t
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.own_tunnel_regions_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, name text, online boolean, rank bigint)
LANGUAGE sql STABLE AS $$
 SELECT r.id,r.name,r.online,row_number() OVER (ORDER BY array_position(s.regions,r.id) NULLS LAST,r.id)
 FROM (SELECT n.region AS id,coalesce(min(named.display_name),n.region) AS name,
   bool_or(n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds'
    AND n.public_ingress_failed_at IS NULL) IS TRUE AS online
  FROM paperboat.selfhost_pool_policies p
  JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
   -- a team's servers serve a person's workspace only while they are in the team
   AND (p.scope_kind='team' OR paperboat.selfhost_scope_visible(i.scope_kind,i.scope_id,p.scope_id))
  JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND n.region IS NOT NULL
  LEFT JOIN paperboat.selfhost_regions named ON named.scope_kind=i.scope_kind AND named.scope_id=i.scope_id AND named.slug=n.region
  WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id GROUP BY n.region) r
 LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND s.mode='self-hosted-only'
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The address machines dial a workspace's own edge at, '' for Paperboat's edges and while none is verified: its carrier host may be an
-- old IP address or a name nobody updated, and its certificate stays for that host.
CREATE FUNCTION paperboat.own_edge_address_v1(wanted_node text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce((SELECT coalesce(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6)) FROM paperboat.control_tunnel_nodes n
 JOIN paperboat.selfhost_installations i ON i.node_id=n.id AND i.state='active' AND i.scope_kind<>'global'
 WHERE n.id=wanted_node AND n.public_ingress_verified_at IS NOT NULL LIMIT 1),'')
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
