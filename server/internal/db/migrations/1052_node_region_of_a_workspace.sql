-- +goose Up
-- The region of an own node is the one each workspace has it in: selfhost_servers.region for the workspace in that row,
-- selfhost_server_accounts.region for the others. control_tunnel_nodes.region stays what the machine itself was installed with; only
-- the node (its edge's entry, its updates, the operator's pages) goes by it.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_server_accounts ALTER COLUMN region DROP DEFAULT, ALTER COLUMN slug DROP DEFAULT;

-- Everyone who has a server, with their own switches, region and node ID. All of them may see and change it alike.
CREATE OR REPLACE VIEW paperboat.selfhost_server_scopes AS
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug FROM paperboat.selfhost_servers WHERE scope_id<>server_id
UNION ALL
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug FROM paperboat.selfhost_server_accounts;

CREATE OR REPLACE VIEW paperboat.selfhost_node_scopes AS
SELECT i.id AS installation_id,i.node_id,i.server_id,i.capability,i.scope_kind,i.scope_id,true AS owner,
 coalesce(CASE i.capability WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END,true)
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=i.scope_kind||':'||i.scope_id) AS uses,
 coalesce(v.region,n.region) AS region
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id WHERE i.scope_kind<>'global'
UNION ALL
SELECT i.id,i.node_id,i.server_id,i.capability,a.scope_kind,a.scope_id,false,
 CASE i.capability WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=a.scope_kind||':'||a.scope_id),a.region
FROM paperboat.selfhost_server_accounts a JOIN paperboat.selfhost_servers v ON v.server_id=a.server_id
JOIN paperboat.selfhost_installations i ON i.server_id=a.server_id AND i.scope_kind<>'global'
JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id;

-- The one answer to "in which region has this workspace this node": of an own node the region of the workspace's own row, or, for a
-- person, of a team they are in that has it (one it may use now first), and NULL when neither has it. Any other node is where it is.
-- +goose StatementBegin
CREATE FUNCTION paperboat.node_region_v1(wanted_node text, wanted_kind text, wanted_id text) RETURNS text LANGUAGE plpgsql STABLE COST 10
 SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 RETURN (SELECT CASE WHEN EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind<>'global')
  THEN (SELECT u.region FROM paperboat.selfhost_node_scopes u WHERE u.node_id=wanted_node
   AND ((u.scope_kind=wanted_kind AND u.scope_id=wanted_id) OR (wanted_kind='account' AND paperboat.selfhost_scope_visible(u.scope_kind,u.scope_id,wanted_id)))
   ORDER BY u.uses IS TRUE DESC,(u.scope_kind=wanted_kind AND u.scope_id=wanted_id) DESC,u.scope_kind,u.scope_id LIMIT 1)
  ELSE (SELECT n.region FROM paperboat.control_tunnel_nodes n WHERE n.id=wanted_node) END);
END $$;
-- +goose StatementEnd

-- What the edge on wanted_node is told as the region of a TCP or UDP tunnel: it listens for those that name its own
-- (control_tunnel_nodes.region). On an own node that is every tunnel whose workspace has the node in the tunnel's region, whatever the
-- workspace calls it, and any other tunnel names a region the node is not in.
-- +goose StatementBegin
CREATE FUNCTION paperboat.edge_entry_v1(wanted_node text, wanted_account text, wanted_team text, wanted_entry text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce((SELECT CASE WHEN paperboat.node_region_v1(n.id,CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END,coalesce(wanted_team,wanted_account))=wanted_entry THEN n.region
  WHEN n.region='elsewhere' THEN 'elsewhere-2' ELSE 'elsewhere' END
 FROM paperboat.control_tunnel_nodes n WHERE n.id=wanted_node
  AND EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=n.id AND i.scope_kind<>'global')),wanted_entry,'')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.workspace_edge_set_allows(wanted_node text, wanted_account text, wanted_team text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT NOT EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND cardinality(s.regions) > 0)
  OR EXISTS (SELECT 1 FROM paperboat.workspace_edge_sets s
    WHERE s.scope_kind = CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END
      AND s.scope_id = coalesce(wanted_team, wanted_account) AND paperboat.node_region_v1(wanted_node, s.scope_kind, s.scope_id) = ANY (s.regions)));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publication_edge_nodes(wanted_kind text, wanted_resource text)
 RETURNS TABLE(node_id text)
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 -- LIMIT 8 is runtimeattachment.MaximumRegionCarriers: every ready node of the pair's regions, primary region first.
 RETURN QUERY WITH resource AS (
 SELECT account_id,paperboat.publication_workspace_team(wanted_kind,wanted_resource) AS team FROM paperboat.preview_leases WHERE wanted_kind='preview' AND id=wanted_resource
 UNION ALL SELECT account_id,paperboat.publication_workspace_team(wanted_kind,wanted_resource) FROM paperboat.tunnels WHERE wanted_kind='tunnel' AND id=wanted_resource), candidates AS (
 SELECT n.id,coalesce(array_position(s.regions,paperboat.node_region_v1(n.id,s.scope_kind,s.scope_id)),9) AS region_rank,EXISTS(SELECT 1 FROM (SELECT expected_records FROM paperboat.preview_domains WHERE wanted_kind='preview' AND preview_id=wanted_resource AND deleted_at IS NULL AND paperboat.workspace_domain_verified(workspace_domain_id) AND conflict_state='clear' UNION ALL SELECT expected_records FROM paperboat.tunnel_domains WHERE wanted_kind='tunnel' AND tunnel_id=wanted_resource AND deleted_at IS NULL AND paperboat.workspace_domain_verified(workspace_domain_id) AND conflict_state='clear') domain CROSS JOIN LATERAL jsonb_array_elements(domain.expected_records) record WHERE record->>'value' IN(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6))) AS retained,row_number() OVER (PARTITION BY n.region ORDER BY n.id) AS serving_rank FROM resource r CROSS JOIN paperboat.control_tunnel_nodes n
 LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=CASE WHEN r.team IS NULL THEN 'account' ELSE 'team' END AND s.scope_id=coalesce(r.team,r.account_id)
 WHERE paperboat.node_workspace_edge_eligible(n.id,r.account_id,r.team)
 AND n.ready AND n.state='ready' AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.public_ingress_verified_at IS NOT NULL AND(n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
 AND (NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements WHERE resource_kind=wanted_kind AND resource_id=wanted_resource)
 OR EXISTS(SELECT 1 FROM paperboat.selfhost_placements p JOIN paperboat.selfhost_installations i ON i.id=p.installation_id WHERE p.resource_kind=wanted_kind AND p.resource_id=wanted_resource AND i.node_id=n.id)))
 -- Managed edges: only the first serving_rank<=4 of a region (edgeset.ServingNodesPerRegion = MaximumRegionCarriers/2;
 -- TestPublicationNodesAreTheServingNodes checks the digit), as edgeset.ServingOnly does for attach. A workspace's own servers
 -- are not limited to the serving set (attach holds carriers to up to MaximumRegionCarriers of them), so all of them stay.
 SELECT id FROM candidates WHERE serving_rank<=4 OR NOT EXISTS(SELECT 1 FROM paperboat.managed_node_authority a WHERE a.node_id=candidates.id) ORDER BY retained DESC,region_rank,id LIMIT 8;
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.own_region_ip_v1(wanted_kind text, wanted_id text, wanted_region text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce(host(n.public_ingress_ipv4),host(n.public_ingress_ipv6)) FROM paperboat.selfhost_pool_policies p
 JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
  AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
 JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id AND paperboat.node_region_v1(n.id,p.scope_kind,p.scope_id)=wanted_region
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

-- A region has the name the workspace itself gave it, or, for a person who has a node through a team they are in, that team.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.own_tunnel_regions_v1(wanted_kind text, wanted_id text) RETURNS TABLE(id text, name text, online boolean, rank bigint)
LANGUAGE sql STABLE AS $$
 SELECT r.id,r.name,r.online,row_number() OVER (ORDER BY array_position(s.regions,r.id) NULLS LAST,r.id)
 FROM (SELECT x.region AS id,coalesce(min(mine.display_name),min(named.display_name),x.region) AS name,
   bool_or(n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds'
    AND n.public_ingress_failed_at IS NULL) IS TRUE AS online
  FROM paperboat.selfhost_pool_policies p
  JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.scope_kind<>'global'
   AND paperboat.selfhost_node_usable_v1(i.id,p.scope_kind,p.scope_id)
  JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
  CROSS JOIN LATERAL (SELECT paperboat.node_region_v1(n.id,p.scope_kind,p.scope_id) AS region) x
  LEFT JOIN paperboat.selfhost_regions mine ON mine.scope_kind=wanted_kind AND mine.scope_id=wanted_id AND mine.slug=x.region
  LEFT JOIN paperboat.selfhost_regions named ON wanted_kind='account' AND named.scope_kind='team' AND named.slug=x.region
   AND EXISTS (SELECT 1 FROM paperboat.selfhost_node_scopes u WHERE u.installation_id=i.id AND u.scope_kind=named.scope_kind AND u.scope_id=named.scope_id)
   AND paperboat.selfhost_scope_visible(named.scope_kind,named.scope_id,wanted_id)
  WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id AND x.region IS NOT NULL GROUP BY x.region) r
 LEFT JOIN paperboat.workspace_edge_sets s ON s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND s.mode='self-hosted-only'
$$;
-- +goose StatementEnd

-- A number is claimed in the tunnel's region, for the nodes that join it later, and on each node of that region ('node:<installation>'):
-- whatever the workspaces that share a node call their regions, one number there is one tunnel's.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.tunnel_port_pools_v1(wanted_tunnel text) RETURNS text[] LANGUAGE plpgsql AS $$
DECLARE
 wanted record;
 policy record;
 own boolean;
 chosen text;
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
  SELECT r.id INTO chosen FROM paperboat.own_tunnel_regions_v1(wanted.kind,wanted.id) r WHERE r.id=wanted.entry_region;
 ELSE
  SELECT o.id INTO chosen FROM paperboat.operator_regions o WHERE o.id=wanted.entry_region;
 END IF;
 IF chosen IS NULL THEN
  SELECT d.id INTO chosen FROM paperboat.default_tunnel_region_v1(wanted.kind,wanted.id) d;
 END IF;
 moved := chosen IS DISTINCT FROM wanted.entry_region;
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

-- A person can have a node themselves in one region and through a team in another (node_region_v1). When the one takes the other's place,
-- the region they chose for their tunnels goes with the node, unless another node still serves the old one or the new one is chosen too.
-- +goose StatementBegin
CREATE FUNCTION paperboat.selfhost_follow_region_v1(wanted_node text, wanted_kind text, wanted_id text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 here text := paperboat.node_region_v1(wanted_node,wanted_kind,wanted_id);
 served text[];
 gone text;
BEGIN
 SELECT p.installation_ids INTO served FROM paperboat.selfhost_pool_policies p
  WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind=wanted_kind AND p.scope_id=wanted_id
   AND EXISTS (SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.id=ANY(p.installation_ids));
 IF served IS NULL OR here IS NULL THEN RETURN; END IF;
 SELECT r.region INTO gone FROM paperboat.workspace_edge_sets s CROSS JOIN LATERAL unnest(s.regions) WITH ORDINALITY AS r(region,place)
  WHERE s.mode='self-hosted-only' AND s.scope_kind=wanted_kind AND s.scope_id=wanted_id AND here<>ALL(s.regions)
   AND NOT EXISTS (SELECT 1 FROM paperboat.selfhost_installations i WHERE i.id=ANY(served) AND i.state='active'
    AND paperboat.selfhost_node_usable_v1(i.id,wanted_kind,wanted_id) AND paperboat.node_region_v1(i.node_id,wanted_kind,wanted_id)=r.region)
  ORDER BY r.place LIMIT 1;
 IF gone IS NOT NULL THEN
  UPDATE paperboat.workspace_edge_sets SET regions=array_replace(regions,gone,here),generation=generation+1 WHERE scope_kind=wanted_kind AND scope_id=wanted_id;
 END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_leave_v1(wanted_server text, wanted_capability text, wanted_kind text, wanted_id text, relay_grace interval) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 left_node record;
BEGIN
 SELECT i.id,i.node_id INTO left_node FROM paperboat.selfhost_installations i
  WHERE i.server_id=wanted_server AND i.capability=wanted_capability AND i.scope_kind<>'global' ORDER BY i.state='active' DESC,i.created_at DESC LIMIT 1;
 IF NOT FOUND THEN RETURN; END IF;
 IF wanted_capability='tunnel' THEN
  IF paperboat.selfhost_node_usable_v1(left_node.id,wanted_kind,wanted_id) THEN -- through a team: the tunnels stay on it
   PERFORM paperboat.selfhost_follow_region_v1(left_node.node_id,wanted_kind,wanted_id);
  ELSE
   UPDATE paperboat.tunnel_public_ports SET released_at=now() WHERE released_at IS NULL AND owner=wanted_kind||':'||wanted_id AND pool='node:'||left_node.id;
   DELETE FROM paperboat.selfhost_placements p USING paperboat.tunnels t WHERE p.installation_id=left_node.id AND p.resource_kind='tunnel'
    AND t.id=p.resource_id AND CASE WHEN wanted_kind='team' THEN t.owner_team_id=wanted_id ELSE t.owner_team_id IS NULL AND t.account_id=wanted_id END;
  END IF;
  INSERT INTO paperboat.workspace_edge_wakes(scope_kind,scope_id) VALUES(wanted_kind,wanted_id) ON CONFLICT DO NOTHING;
 ELSE
  WITH people AS (SELECT wanted_id AS id WHERE wanted_kind='account'
   UNION SELECT m.account_id FROM paperboat.team_members m WHERE wanted_kind='team' AND m.team_id=wanted_id AND m.active)
  INSERT INTO paperboat.relay_pool_handovers(node_id,account_id,close_at) SELECT left_node.node_id,u.id,now()+relay_grace FROM people p JOIN paperboat.users u ON u.id=p.id
   WHERE NOT paperboat.node_pool_eligible(left_node.node_id,u.id,'relay') ON CONFLICT DO NOTHING;
  -- as selfhost.revokeIneligibleSQL: the grants they hold end, and the next network configuration names their other relays
  UPDATE paperboat.peer_network_identities SET relay_revocation_generation=greatest(config_generation,relay_revocation_generation)+1,
   config_generation=greatest(config_generation,relay_revocation_generation)+1,updated_at=now()
   WHERE user_id IN (SELECT wanted_id WHERE wanted_kind='account' UNION SELECT m.account_id FROM paperboat.team_members m WHERE wanted_kind='team' AND m.team_id=wanted_id AND m.active);
 END IF;
END $$;
-- +goose StatementEnd

-- Whoever added a server stops being the one who has it: the account that uses it longest gets the server's row, and the two change places,
-- each with its own switches, region and node ID. When nobody else has it, it is no account's (scope_id is its own server_id) and its
-- owner's switches are off: the machine stays paired and idle until somebody runs an install line on it again (selfhost.JoinNode).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_hand_over_v1(wanted_server text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 old record;
 heir record;
BEGIN
 SELECT * INTO old FROM paperboat.selfhost_servers WHERE server_id=wanted_server FOR UPDATE;
 SELECT * INTO heir FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server ORDER BY created_at,scope_kind,scope_id LIMIT 1;
 IF FOUND THEN
  UPDATE paperboat.selfhost_servers SET scope_kind=heir.scope_kind,scope_id=heir.scope_id,runs_tunnels=heir.runs_tunnels,runs_relay=heir.runs_relay,region=heir.region,slug=heir.slug
   WHERE server_id=wanted_server;
  UPDATE paperboat.selfhost_installations SET scope_kind=heir.scope_kind,scope_id=heir.scope_id WHERE server_id=wanted_server;
  DELETE FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server AND scope_kind=heir.scope_kind AND scope_id=heir.scope_id;
 ELSE
  UPDATE paperboat.selfhost_servers SET scope_kind='account',scope_id=server_id,runs_tunnels=false,runs_relay=false WHERE server_id=wanted_server;
  UPDATE paperboat.selfhost_installations SET scope_kind='account',scope_id=server_id WHERE server_id=wanted_server;
 END IF;
 INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug)
  VALUES(wanted_server,old.scope_kind,old.scope_id,old.runs_tunnels,old.runs_relay,old.region,old.slug);
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
