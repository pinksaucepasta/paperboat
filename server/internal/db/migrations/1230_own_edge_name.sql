-- +goose Up
-- One DNS name for all of a workspace's own edges, kept by the server (selfhost.NodeNames). The customer's DNS points at the
-- name and never holds an address, so what an edge may serve no longer depends on the addresses once written into a domain. Own edges
-- pass visitors on to each other as Paperboat's do, and a machine holds carriers to at most 2 edges of each of its 2 regions.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
-- The label of the name: a mark that tells nobody whose it is, made from the workspace's id alone, so no workspace can have
-- another's. A region's label (tunnel_region_label_v1) always has a '-' before its last 8 characters, this one never.
CREATE FUNCTION paperboat.own_workspace_label_v1(wanted_kind text, wanted_id text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
SELECT 'own-'||md5(wanted_kind||':'||wanted_id)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Whether label is one of Paperboat's own names for edges, so no tunnel may have it.
CREATE OR REPLACE FUNCTION paperboat.tunnel_region_label_reserved_v1(label text) RETURNS boolean LANGUAGE sql STABLE AS $$
SELECT label ~ '^own-(.*-[0-9a-f]{8}|[0-9a-f]{32})$' OR EXISTS (SELECT 1 FROM paperboat.operator_regions WHERE replace(id,'_','-')=label)
$$;
-- +goose StatementEnd

-- Every own edge a workspace may send its tunnels over: the members of its pool, a shared node in the pool of each workspace that uses it.
-- The one source of the workspace's DNS name (selfhost.NodeNames) and of which own edges may forward to each other, for which workspace.
CREATE VIEW paperboat.own_edge_members_v1 AS
SELECT DISTINCT p.scope_kind,p.scope_id,i.node_id FROM paperboat.selfhost_pool_policies p
JOIN paperboat.selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.capability='tunnel' AND i.state='active' AND i.scope_kind<>'global'
WHERE p.capability='tunnel' AND p.mode='self-hosted-only' AND p.scope_kind IN ('account','team')
 AND paperboat.node_edge_eligible_core(i.node_id,CASE WHEN p.scope_kind='account' THEN p.scope_id END,CASE WHEN p.scope_kind='team' THEN p.scope_id END);

-- +goose StatementBegin
-- The edges a machine holds its workspace's carriers to: of each region of the pair the 2 (runtimewire.MaximumRegionCarriers/2, checked
-- by TestMachineNodesPerRegion) with the highest place in an order that is the machine's own. So machines spread over all nodes of a
-- region, a new node takes over only its share of them, and when one goes the next in the order takes its place. A node one of the
-- machine's tunnels is pinned to comes first, and one visitors cannot reach comes last.
CREATE FUNCTION paperboat.machine_edge_nodes_v1(wanted_machine text, wanted_account text, wanted_team text) RETURNS TABLE(node_id text) LANGUAGE plpgsql STABLE
 SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 RETURN QUERY SELECT r.id FROM (
  SELECT n.id,row_number() OVER (PARTITION BY paperboat.node_region_v1(n.id,CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END,coalesce(wanted_team,wanted_account))
   ORDER BY EXISTS(SELECT 1 FROM paperboat.endpoints e JOIN paperboat.selfhost_placements p ON p.resource_kind='tunnel' AND p.resource_id=e.tunnel_id
     JOIN paperboat.selfhost_installations i ON i.id=p.installation_id
     WHERE e.agent_machine_id=wanted_machine AND e.desired_state='active' AND i.node_id=n.id) DESC,
    n.public_ingress_verified_at IS NOT NULL AND n.public_ingress_failed_at IS NULL DESC,hashtextextended(wanted_machine||':'||n.id,0),n.id) AS place
  FROM paperboat.control_tunnel_nodes n
  WHERE n.ready AND n.state='ready' AND n.drain_deadline IS NULL AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
   AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now() AND n.capacity_observed_at>now()-interval '30 seconds'
   AND n.carrier_endpoint_host IS NOT NULL AND n.carrier_endpoint_tcp_port IS NOT NULL AND n.carrier_endpoint_quic_port IS NOT NULL
   AND n.carrier_server_spki_sha256 IS NOT NULL AND n.carrier_server_certificate_chain_pem IS NOT NULL
   -- of Paperboat's own edges only those visitors can reach
   AND (n.public_ingress_verified_at IS NOT NULL AND (n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
    OR NOT EXISTS(SELECT 1 FROM paperboat.managed_node_authority a WHERE a.node_id=n.id))
   AND paperboat.node_workspace_edge_eligible(n.id,wanted_account,wanted_team)) r
 WHERE r.place<=2;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Migration 1052's function: every live edge that may serve the publication, or the one it is pinned to. Any of them may hold its
-- machine's carrier, and one that does not passes a visitor on. The addresses in a domain's records order nothing any more, and
-- previews, which nothing makes any more, are not read.
CREATE OR REPLACE FUNCTION paperboat.publication_edge_nodes(wanted_kind text, wanted_resource text)
 RETURNS TABLE(node_id text)
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN QUERY SELECT n.id FROM (SELECT t.account_id,paperboat.publication_workspace_team(wanted_kind,wanted_resource) AS team
   FROM paperboat.tunnels t WHERE wanted_kind='tunnel' AND t.id=wanted_resource) r
 CROSS JOIN paperboat.control_tunnel_nodes n
 WHERE n.ready AND n.state='ready' AND n.drain_deadline IS NULL AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.roles @> ARRAY['edge']::text[] AND n.transports @> ARRAY['http2','http3']::text[]
 AND n.public_ingress_verified_at IS NOT NULL AND(n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL)
 AND (NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements WHERE resource_kind=wanted_kind AND resource_id=wanted_resource)
 OR EXISTS(SELECT 1 FROM paperboat.selfhost_placements p JOIN paperboat.selfhost_installations i ON i.id=p.installation_id WHERE p.resource_kind=wanted_kind AND p.resource_id=wanted_resource AND i.node_id=n.id))
 AND paperboat.node_workspace_edge_eligible(n.id,r.account_id,r.team);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Migration 1020's function without the comparison of the node's addresses with the domain's records.
CREATE OR REPLACE FUNCTION paperboat.node_route_eligible(wanted_node text, wanted_account text, wanted_route text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_routes route JOIN paperboat.tunnels t ON t.id=route.tunnel_id JOIN paperboat.control_tunnel_nodes ingress ON ingress.id=wanted_node WHERE route.id=wanted_route AND t.account_id=wanted_account
 AND paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,paperboat.publication_workspace_team('tunnel',t.id))
 AND(NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements WHERE resource_kind='tunnel' AND resource_id=t.id) OR EXISTS(SELECT 1 FROM paperboat.selfhost_placements placement JOIN paperboat.selfhost_installations i ON i.id=placement.installation_id WHERE placement.resource_kind='tunnel' AND placement.resource_id=t.id AND i.node_id=wanted_node))
 AND(paperboat.workspace_edge_mode(wanted_account,paperboat.publication_workspace_team('tunnel',t.id))='managed-only' OR ((wanted_node IN(SELECT node_id FROM paperboat.publication_edge_nodes('tunnel',t.id)) OR paperboat.publication_edge_node_draining_held('tunnel',t.id,wanted_node)) AND (route.protocol NOT IN('http','tls') OR EXISTS(SELECT 1 FROM paperboat.tunnel_domains d WHERE (d.route_id=route.id OR route.protocol='http' AND d.tunnel_id=route.tunnel_id AND d.hostname=COALESCE(route.match_hostname,'*.'||route.wildcard_suffix)) AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname) AND (ingress.public_ingress_ipv4 IS NOT NULL OR ingress.public_ingress_ipv6 IS NOT NULL)))))) OR paperboat.selfhost_route_handoff_held(wanted_node,wanted_account,wanted_route);
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Migration 590's function without the same comparison.
CREATE OR REPLACE FUNCTION paperboat.node_preview_eligible(wanted_node text, wanted_account text, wanted_preview text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
BEGIN
 RETURN (SELECT EXISTS(SELECT 1 FROM paperboat.preview_leases p JOIN paperboat.control_tunnel_nodes ingress ON ingress.id=wanted_node WHERE p.id=wanted_preview AND p.account_id=wanted_account
 AND paperboat.node_workspace_edge_eligible(wanted_node,wanted_account,p.owner_team_id)
 AND(NOT EXISTS(SELECT 1 FROM paperboat.selfhost_placements WHERE resource_kind='preview' AND resource_id=p.id) OR EXISTS(SELECT 1 FROM paperboat.selfhost_placements placement JOIN paperboat.selfhost_installations i ON i.id=placement.installation_id WHERE placement.resource_kind='preview' AND placement.resource_id=p.id AND i.node_id=wanted_node))
 AND(paperboat.workspace_edge_mode(wanted_account,p.owner_team_id)='managed-only' OR ((wanted_node IN(SELECT node_id FROM paperboat.publication_edge_nodes('preview',p.id)) OR paperboat.publication_edge_node_draining_held('preview',p.id,wanted_node)) AND EXISTS(SELECT 1 FROM paperboat.preview_domains d WHERE d.preview_id=p.id AND d.account_id=wanted_account AND d.deleted_at IS NULL AND paperboat.workspace_domain_verified(d.workspace_domain_id) AND d.conflict_state='clear' AND paperboat.selfhost_publication_hostname_allowed(d.hostname) AND (ingress.public_ingress_ipv4 IS NOT NULL OR ingress.public_ingress_ipv6 IS NOT NULL))))) OR paperboat.selfhost_preview_handoff_held(wanted_node,wanted_account,wanted_preview));
END
$function$;
-- +goose StatementEnd

-- +goose StatementBegin
-- What an edge is told as the region of a TCP or UDP tunnel, and names to an edge it passes a visitor on to. Of a workspace's own edges it
-- is a mark of the workspace and its region, the same on every node, whatever each was installed as; Paperboat's edges use the region itself.
CREATE OR REPLACE FUNCTION paperboat.edge_entry_v1(wanted_node text, wanted_account text, wanted_team text, wanted_entry text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT CASE WHEN wanted_entry IS NULL THEN ''
 WHEN EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind<>'global')
 THEN 'own-'||md5(CASE WHEN wanted_team IS NULL THEN 'account' ELSE 'team' END||':'||coalesce(wanted_team,wanted_account)||':'||wanted_entry) ELSE wanted_entry END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The entries an edge listens for: its region, or, of an own node, the region each workspace that uses it has it in.
CREATE FUNCTION paperboat.node_entries_v1(wanted_node text) RETURNS text[] LANGUAGE sql STABLE AS $$
SELECT CASE WHEN EXISTS(SELECT 1 FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind<>'global')
 THEN ARRAY(SELECT paperboat.edge_entry_v1(wanted_node,CASE WHEN m.scope_kind='account' THEN m.scope_id END,CASE WHEN m.scope_kind='team' THEN m.scope_id END,
   paperboat.node_region_v1(wanted_node,m.scope_kind,m.scope_id)) FROM paperboat.own_edge_members_v1 m
  WHERE m.node_id=wanted_node AND paperboat.node_region_v1(wanted_node,m.scope_kind,m.scope_id) IS NOT NULL ORDER BY 1)
 ELSE ARRAY(SELECT n.region FROM paperboat.control_tunnel_nodes n WHERE n.id=wanted_node AND n.region<>'') END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
