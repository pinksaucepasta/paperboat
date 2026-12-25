-- +goose Up
-- The nodes for everyone that run already: one server per machine, numbered in its region (as 892 did for the workspaces' own).
SET LOCAL lock_timeout = '5s';
WITH machines AS (
 SELECT i.installation_public_key AS key,i.scope_id,min(i.name) AS name,min(n.region) AS region,min(i.created_at) AS created_at,
  coalesce(min(host(coalesce(n.public_ingress_ipv4,n.public_ingress_ipv6))),min(coalesce((SELECT min(a) FROM unnest(i.endpoint_addresses) a WHERE a LIKE '%.%'),i.endpoint_addresses[1])),min(n.endpoint_host)) AS address,
  bool_or(i.capability='tunnel') AS tunnels,bool_or(i.capability='relay') AS relay
 FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
 WHERE i.state='active' AND i.scope_kind='global' AND i.server_id IS NULL AND n.region IS NOT NULL GROUP BY 1,2
), numbered AS (
 SELECT *,'srv_'||gen_random_uuid() AS server_id,row_number() OVER (PARTITION BY base ORDER BY created_at,key) AS number
 FROM (SELECT *,rtrim(left(replace(region,'_','-'),34),'-') AS base FROM machines) m
), added AS (
 INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address,runs_tunnels,runs_relay,created_at)
 SELECT server_id,'global',scope_id,base||'-'||number,name,region,address,tunnels,relay,created_at FROM numbered
)
UPDATE paperboat.selfhost_installations i SET server_id=m.server_id FROM numbered m
WHERE i.installation_public_key=m.key AND i.scope_kind='global' AND i.scope_id=m.scope_id AND i.state='active' AND i.server_id IS NULL;

-- +goose Down
SELECT 1;
