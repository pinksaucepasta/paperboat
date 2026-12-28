-- +goose Up
-- The name of an own node and the time it was added are each workspace's own, as its region and node ID are: selfhost_servers has them
-- for the workspace in that row, selfhost_server_accounts for the others. selfhost_installations.name is read only of a node for
-- everyone, or of one without a server.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.selfhost_server_accounts ADD COLUMN name text NOT NULL DEFAULT '';

CREATE OR REPLACE VIEW paperboat.selfhost_server_scopes AS
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug,name,created_at FROM paperboat.selfhost_servers WHERE scope_id<>server_id
UNION ALL
SELECT server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug,name,created_at FROM paperboat.selfhost_server_accounts;

CREATE OR REPLACE VIEW paperboat.selfhost_node_scopes AS
SELECT i.id AS installation_id,i.node_id,i.server_id,i.capability,i.scope_kind,i.scope_id,true AS owner,
 coalesce(CASE i.capability WHEN 'tunnel' THEN v.runs_tunnels ELSE v.runs_relay END,true)
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=i.scope_kind||':'||i.scope_id) AS uses,
 coalesce(v.region,n.region) AS region,coalesce(v.name,i.name) AS name,coalesce(v.created_at,i.created_at) AS created_at
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
LEFT JOIN paperboat.selfhost_servers v ON v.server_id=i.server_id WHERE i.scope_kind<>'global'
UNION ALL
SELECT i.id,i.node_id,i.server_id,i.capability,a.scope_kind,a.scope_id,false,
 CASE i.capability WHEN 'tunnel' THEN a.runs_tunnels ELSE a.runs_relay END
  OR (n.drain_deadline IS NOT NULL AND CASE i.capability WHEN 'tunnel' THEN v.tunnels_last ELSE v.relay_last END=a.scope_kind||':'||a.scope_id),
 a.region,a.name,a.created_at
FROM paperboat.selfhost_server_accounts a JOIN paperboat.selfhost_servers v ON v.server_id=a.server_id
JOIN paperboat.selfhost_installations i ON i.server_id=a.server_id AND i.scope_kind<>'global'
JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id;

-- The one answer to "what does this workspace call this node": the name in the workspace's own row, or, for a person who has it only
-- through a team they are in, that team's, and NULL when neither has it. A node for everyone has its own.
-- +goose StatementBegin
CREATE FUNCTION paperboat.node_name_v1(wanted_node text, wanted_kind text, wanted_id text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT coalesce((SELECT u.name FROM paperboat.selfhost_node_scopes u WHERE u.node_id=wanted_node
   AND ((u.scope_kind=wanted_kind AND u.scope_id=wanted_id) OR (wanted_kind='account' AND paperboat.selfhost_scope_visible(u.scope_kind,u.scope_id,wanted_id)))
   ORDER BY (u.scope_kind=wanted_kind AND u.scope_id=wanted_id) DESC,u.scope_kind,u.scope_id LIMIT 1),
  (SELECT i.name FROM paperboat.selfhost_installations i WHERE i.node_id=wanted_node AND i.scope_kind='global'))
$$;
-- +goose StatementEnd

-- selfhost_hand_over_v1 (1052): the two that change places also keep their names and the times they added it.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.selfhost_hand_over_v1(wanted_server text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 old record;
 heir record;
BEGIN
 SELECT * INTO old FROM paperboat.selfhost_servers WHERE server_id=wanted_server FOR UPDATE;
 SELECT * INTO heir FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server ORDER BY created_at,scope_kind,scope_id LIMIT 1;
 IF FOUND THEN
  UPDATE paperboat.selfhost_servers SET scope_kind=heir.scope_kind,scope_id=heir.scope_id,runs_tunnels=heir.runs_tunnels,runs_relay=heir.runs_relay,region=heir.region,slug=heir.slug,name=heir.name,created_at=heir.created_at
   WHERE server_id=wanted_server;
  UPDATE paperboat.selfhost_installations SET scope_kind=heir.scope_kind,scope_id=heir.scope_id WHERE server_id=wanted_server;
  DELETE FROM paperboat.selfhost_server_accounts WHERE server_id=wanted_server AND scope_kind=heir.scope_kind AND scope_id=heir.scope_id;
 ELSE
  UPDATE paperboat.selfhost_servers SET scope_kind='account',scope_id=server_id,runs_tunnels=false,runs_relay=false WHERE server_id=wanted_server;
  UPDATE paperboat.selfhost_installations SET scope_kind='account',scope_id=server_id WHERE server_id=wanted_server;
 END IF;
 INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,runs_tunnels,runs_relay,region,slug,name,created_at)
  VALUES(wanted_server,old.scope_kind,old.scope_id,old.runs_tunnels,old.runs_relay,old.region,old.slug,old.name,old.created_at);
END $$;
-- +goose StatementEnd

-- record_edge_bandwidth (757): the node has the name of the workspace whose use it is.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.record_edge_bandwidth(p_operation text,p_workspace text,p_actor text,p_node text,p_route text,p_revision bigint,p_direction text,p_bytes bigint,p_start timestamptz,p_end timestamptz)
 RETURNS void LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 PERFORM paperboat.record_bandwidth('edge:'||p_operation,r.workspace,
 CASE WHEN r.preview_id IS NOT NULL THEN 'preview' WHEN r.tunnel_id IS NOT NULL THEN 'tunnel' ELSE 'route' END,
 coalesce(r.preview_id,r.tunnel_id,p_route),coalesce(r.name,p_route),'',coalesce(m.id,''),coalesce(m.alias,''),
 'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
 p_node,coalesce(paperboat.node_name_v1(p_node,CASE WHEN r.workspace LIKE 'team:%' THEN 'team' ELSE 'account' END,split_part(r.workspace,':',2)),p_node),
 CASE WHEN p_direction='ingress' THEN p_bytes ELSE 0 END,CASE WHEN p_direction='egress' THEN p_bytes ELSE 0 END,p_start,p_end,p_actor)
 FROM (SELECT p.id preview_id,t.id tunnel_id,CASE WHEN p.id IS NOT NULL THEN p.endpoint ELSE t.name END AS name,coalesce(p.owner_machine_id,t.created_by_host_id) machine_id,
   coalesce(p_workspace,CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id) WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id) END) workspace
  FROM (SELECT 1) one
  LEFT JOIN LATERAL (SELECT e.preview_lease_id AS preview_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='preview' WHERE er.id=p_route AND er.revision=p_revision LIMIT 1) pa ON true
  LEFT JOIN paperboat.preview_leases p ON p.id=pa.preview_id
  LEFT JOIN paperboat.tunnel_routes tr ON tr.id=p_route
  LEFT JOIN paperboat.tunnels t ON t.id=tr.tunnel_id AND p.id IS NULL) r
 LEFT JOIN paperboat.user_machines m ON m.id=r.machine_id
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=p_node
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=p_node
 WHERE r.workspace IS NOT NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
