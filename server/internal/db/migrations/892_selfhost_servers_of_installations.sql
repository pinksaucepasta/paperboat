-- +goose Up
-- The servers that are already added: one per machine and workspace, numbered in its region (home-1).
SET LOCAL lock_timeout = '5s';
WITH machines AS (
 SELECT i.installation_public_key AS key,i.scope_kind,i.scope_id,min(i.name) AS name,min(n.region) AS region,min(i.created_at) AS created_at,
  coalesce(min(host(coalesce(n.public_ingress_ipv4,n.public_ingress_ipv6))),min(n.endpoint_host)) AS address,
  bool_or(i.capability='tunnel') AS tunnels,bool_or(i.capability='relay') AS relay
 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.state='active' AND i.scope_kind IN ('account','team') AND n.region IS NOT NULL GROUP BY 1,2,3
), numbered AS (
 SELECT *,'srv_'||gen_random_uuid() AS server_id,row_number() OVER (PARTITION BY scope_kind,scope_id ORDER BY created_at,key) AS number FROM machines
), added AS (
 INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address,runs_tunnels,runs_relay,created_at)
 SELECT server_id,scope_kind,scope_id,rtrim(left(replace(region,'_','-'),34),'-')||'-'||number,name,region,address,tunnels,relay,created_at FROM numbered
)
UPDATE paperboat.selfhost_installations i SET server_id=m.server_id FROM numbered m
WHERE i.installation_public_key=m.key AND i.scope_kind=m.scope_kind AND i.scope_id=m.scope_id AND i.state='active';

-- +goose Down
SELECT 1;
