-- +goose Up
-- The names of a workspace's own nodes are under a domain of their own (config tunnel.target_base_domain), no longer under the one the
-- tunnels of Paperboat's nodes have. The published name says which.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
-- The host of a region's TCP and UDP addresses. Paperboat's: <region>.<base>. The workspace's own: <region>.<domain> while DNS has the
-- record the Domains page asks for, a CNAME to the region's published name (selfhost.NodeNames), under the first verified domain by name
-- where no web tunnel has the name; else an edge's IP address, '' while none is known. Never a name of Paperboat's.
CREATE OR REPLACE FUNCTION paperboat.tunnel_region_host_v1(wanted_kind text, wanted_id text, region text, own boolean, base text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT CASE WHEN NOT own THEN paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,false)||'.'||base ELSE coalesce(
 (SELECT d.name FROM (SELECT rtrim(replace(region,'_','-'),'-')||'.'||w.hostname AS name,w.hostname,w.observed_records FROM paperboat.workspace_domains w
   WHERE w.ownership_state='verified' AND CASE WHEN wanted_kind='team' THEN w.owner_team_id=wanted_id ELSE w.owner_team_id IS NULL AND w.account_id=wanted_id END) d
  JOIN paperboat.edge_dns_publications p ON p.owner_id='tunnel_region:'||paperboat.tunnel_region_label_v1(wanted_kind,wanted_id,region,true)
  WHERE d.observed_records @> to_jsonb(d.name||' CNAME '||p.hostname)
   AND NOT paperboat.tunnel_region_name_taken_v1(d.name) ORDER BY d.hostname LIMIT 1),
 paperboat.own_region_ip_v1(wanted_kind,wanted_id,region),'') END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT 1;
