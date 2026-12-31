-- +goose Up
-- A TCP or UDP tunnel keeps its region, address and number for as long as it exists, whatever happens to the workspace's regions. Only a
-- person who changes between Paperboat's nodes and their own gives it others. On own nodes it is at <region>.<a domain of the workspace>,
-- which leads to every node of the region, and never at one node's IP address: without such a domain it cannot be there.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnels and workspace_domains

-- The domain the ports of a tunnel on own nodes are at, chosen once. A domain with one is in use (ListWorkspaceDomainUses).
CREATE TABLE paperboat.tunnel_entry_domains (
 tunnel_id text PRIMARY KEY REFERENCES paperboat.tunnels(id) ON DELETE CASCADE,
 domain_id text NOT NULL REFERENCES paperboat.workspace_domains(id) ON DELETE CASCADE
);
CREATE INDEX tunnel_entry_domains_domain_idx ON paperboat.tunnel_entry_domains (domain_id);

-- The regions a workspace has nodes of its own in, whichever nodes it uses now.
CREATE VIEW paperboat.own_node_regions_v1 AS
SELECT DISTINCT u.scope_kind,u.scope_id,i.node_id,paperboat.node_region_v1(i.node_id,u.scope_kind,u.scope_id) AS region
FROM paperboat.selfhost_node_scopes u JOIN paperboat.selfhost_installations i ON i.id=u.installation_id AND i.state='active' AND i.capability='tunnel'
WHERE paperboat.selfhost_node_usable_v1(i.id,u.scope_kind,u.scope_id) AND paperboat.node_region_v1(i.node_id,u.scope_kind,u.scope_id) IS NOT NULL;

-- +goose StatementBegin
-- The domain a new TCP or UDP tunnel in an own region is at: the first verified one by name whose DNS has the record the Domains page
-- asks for, a CNAME of <region>.<domain> to the region's published name (selfhost.NodeNames), where no web tunnel has that name.
CREATE FUNCTION paperboat.ready_region_domain_v1(wanted_kind text, wanted_id text, region text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT d.id FROM (SELECT w.id,rtrim(replace(region,'_','-'),'-')||'.'||w.hostname AS name,w.hostname,w.observed_records FROM paperboat.workspace_domains w
  WHERE w.ownership_state='verified' AND w.purpose='tunnels'
   AND CASE WHEN wanted_kind='team' THEN w.owner_team_id=wanted_id ELSE w.owner_team_id IS NULL AND w.account_id=wanted_id END) d
 JOIN paperboat.edge_dns_publications p ON p.owner_id='tunnel_region:'||paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,true)
 WHERE d.observed_records @> to_jsonb(d.name||' CNAME '||p.hostname) AND NOT paperboat.tunnel_region_name_taken_v1(d.name)
 ORDER BY d.hostname LIMIT 1
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The host a new TCP or UDP tunnel in a region gets: <region>.<base> on Paperboat's nodes, <region>.<domain> on own ones, '' while no
-- domain is ready.
CREATE OR REPLACE FUNCTION paperboat.tunnel_region_host_v1(wanted_kind text, wanted_id text, region text, own boolean, base text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT CASE WHEN NOT own THEN paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,false)||'.'||base
 ELSE coalesce((SELECT rtrim(replace(region,'_','-'),'-')||'.'||w.hostname FROM paperboat.workspace_domains w
  WHERE w.id=paperboat.ready_region_domain_v1(wanted_kind,wanted_id,region)),'') END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Migration 1052's function with the tunnel's own address: on own nodes under the domain it was given.
CREATE OR REPLACE FUNCTION paperboat.tunnel_entry_v1(wanted_tunnel text) RETURNS TABLE(id text, host text, name text, online boolean) LANGUAGE sql STABLE AS $$
 SELECT t.region,CASE WHEN NOT t.own THEN paperboat.tunnel_region_host_v1(t.kind,t.id,t.region,false,t.base)
   ELSE coalesce((SELECT rtrim(replace(t.region,'_','-'),'-')||'.'||w.hostname FROM paperboat.tunnel_entry_domains e
    JOIN paperboat.workspace_domains w ON w.id=e.domain_id WHERE e.tunnel_id=wanted_tunnel),'') END,
  CASE WHEN t.own THEN coalesce((SELECT r.name FROM paperboat.own_tunnel_regions_v1(t.kind,t.id) r WHERE r.id=t.region),
    (SELECT r.display_name FROM paperboat.selfhost_regions r WHERE r.scope_kind=t.kind AND r.scope_id=t.id AND r.slug=t.region),t.region)
   ELSE coalesce((SELECT o.display_name FROM paperboat.operator_regions o WHERE o.id=t.region),t.region) END,
  EXISTS (SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.roles @> ARRAY['edge']::text[]
   AND n.state IN ('ready','draining') AND n.last_heartbeat_at>now()-interval '15 seconds' AND (n.drain_deadline IS NULL OR n.drain_deadline>now()) AND n.public_ingress_failed_at IS NULL
   AND CASE WHEN t.own THEN EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids)
      WHERE p.capability='tunnel' AND p.scope_kind=t.kind AND p.scope_id=t.id AND i.node_id=n.id AND i.state='active' AND paperboat.node_region_v1(n.id,t.kind,t.id)=t.region
       AND paperboat.selfhost_node_usable_v1(i.id,t.kind,t.id))
     ELSE n.region=t.region AND EXISTS (SELECT 1 FROM paperboat.managed_node_authority m JOIN paperboat.operator_regions o ON o.id=m.region_id AND o.enabled
      WHERE m.node_id=n.id AND m.retired_at IS NULL) END)
 FROM (SELECT x.entry_region AS region,substring(x.stable_endpoint from position('.' in x.stable_endpoint)+1) AS base,s.kind,s.id,EXISTS (SELECT 1 FROM paperboat.selfhost_pool_policies p
   WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=s.kind AND p.scope_id=s.id) AS own
  FROM paperboat.tunnels x CROSS JOIN LATERAL (SELECT CASE WHEN x.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(x.owner_team_id,x.account_id) AS id) s
  WHERE x.id=wanted_tunnel AND x.entry_region IS NOT NULL AND EXISTS (SELECT 1 FROM paperboat.tunnel_routes r
   WHERE r.tunnel_id=x.id AND r.protocol IN ('tcp','udp') AND (r.deleted_at IS NULL OR x.desired_state='deleted'))) t
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Migration 1052's function, where a tunnel whose numbers are claimed in an own region stays in it, also while the region has no node, and
-- one that comes to own nodes gets the domain it is at.
CREATE OR REPLACE FUNCTION paperboat.tunnel_port_pools_v1(wanted_tunnel text) RETURNS text[] LANGUAGE plpgsql AS $$
DECLARE
 wanted record;
 policy record;
 own boolean;
 stays boolean := false; -- its numbers are claimed in its own region already
 chosen text;
 domain text;
 waiting text;
 moved boolean;
 pools text[];
BEGIN
 SELECT t.entry_region,CASE WHEN t.owner_team_id IS NULL THEN 'account' ELSE 'team' END AS kind,coalesce(t.owner_team_id,t.account_id) AS id
  INTO wanted FROM paperboat.tunnels t WHERE t.id=wanted_tunnel;
 -- Share-locked: a change of the workspace's edges waits for the claims made under the old answer (and then sees them), or
 -- is waited for.
 SELECT mode,installation_ids INTO policy FROM paperboat.selfhost_pool_policies
  WHERE capability='tunnel' AND scope_kind=wanted.kind AND scope_id=wanted.id FOR SHARE;
 own := FOUND AND policy.mode='self-hosted-only';
 IF own THEN
  stays := EXISTS (SELECT 1 FROM paperboat.tunnel_public_ports c WHERE c.tunnel_id=wanted_tunnel AND c.released_at IS NULL
   AND c.pool=wanted.kind||':'||wanted.id||':'||wanted.entry_region);
  IF stays THEN
   chosen := wanted.entry_region;
  ELSE
   SELECT r.id INTO chosen FROM paperboat.own_tunnel_regions_v1(wanted.kind,wanted.id) r WHERE r.id=wanted.entry_region;
  END IF;
 ELSE
  SELECT o.id INTO chosen FROM paperboat.operator_regions o WHERE o.id=wanted.entry_region;
 END IF;
 IF chosen IS NULL THEN
  SELECT d.id INTO chosen FROM paperboat.default_tunnel_region_v1(wanted.kind,wanted.id) d;
 END IF;
 moved := chosen IS DISTINCT FROM wanted.entry_region;
 IF NOT own THEN
  DELETE FROM paperboat.tunnel_entry_domains WHERE tunnel_id=wanted_tunnel;
 ELSIF chosen IS NULL THEN
  RAISE EXCEPTION USING ERRCODE='23514',CONSTRAINT='tunnel_region_domain',
   MESSAGE='TCP and UDP tunnels on your own nodes need a node there. Add one first.';
 ELSIF NOT stays AND (moved OR NOT EXISTS (SELECT 1 FROM paperboat.tunnel_entry_domains e WHERE e.tunnel_id=wanted_tunnel)) THEN
  domain := paperboat.ready_region_domain_v1(wanted.kind,wanted.id,chosen);
  IF domain IS NULL THEN
   SELECT w.hostname INTO waiting FROM paperboat.workspace_domains w WHERE w.purpose='tunnels'
    AND CASE WHEN wanted.kind='team' THEN w.owner_team_id=wanted.id ELSE w.owner_team_id IS NULL AND w.account_id=wanted.id END
    ORDER BY w.ownership_state='verified' DESC,w.hostname LIMIT 1;
   -- Shown to the user as it is (tunnelv1.translate, selfhost.portTaken).
   RAISE EXCEPTION USING ERRCODE='23514',CONSTRAINT='tunnel_region_domain',MESSAGE=CASE WHEN waiting IS NULL
    THEN 'TCP and UDP tunnels on your own nodes need a domain of your own. Add one on the Domains page first.'
    ELSE 'TCP and UDP tunnels on your own nodes need the DNS record of '||rtrim(replace(chosen,'_','-'),'-')||'.'||waiting||'. Set it as the Domains page shows, then try again.' END;
  END IF;
  INSERT INTO paperboat.tunnel_entry_domains(tunnel_id,domain_id) VALUES(wanted_tunnel,domain) ON CONFLICT (tunnel_id) DO UPDATE SET domain_id=excluded.domain_id;
 END IF;
 IF moved THEN
  UPDATE paperboat.tunnels SET entry_region=chosen WHERE id=wanted_tunnel;
 END IF;
 IF NOT own THEN
  pools := ARRAY[coalesce(chosen,'-')];
 ELSE
  pools := ARRAY(SELECT wanted.kind||':'||wanted.id||':'||coalesce(chosen,'') UNION SELECT 'node:'||u.installation_id
  FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=ANY(policy.installation_ids) AND u.region=chosen
   AND ((u.scope_kind=wanted.kind AND u.scope_id=wanted.id) OR (wanted.kind='account' AND u.scope_kind='team'
    AND EXISTS (SELECT 1 FROM paperboat.team_members m WHERE m.team_id=u.scope_id AND m.account_id=wanted.id))) ORDER BY 1); -- also a team they left: they may come back
 END IF;
 IF moved THEN
  PERFORM paperboat.move_public_ports_v1(wanted_tunnel,wanted.kind||':'||wanted.id,pools); -- all its numbers go with it, or none
 END IF;
 RETURN pools;
END $$;
-- +goose StatementEnd

DROP FUNCTION paperboat.own_region_ip_v1(text,text,text);

-- +goose Down
SELECT 1;
