-- +goose Up
-- Browser terminals, recordings and Inbox downloads report control_routes.id (route_<uuid>) with
-- their usage_accounting_authorities authority_id (edge/internal/edgehttp/browser_terminal_bridge.go).
-- record_edge_bandwidth (1054) only checked endpoint_routes (previews) and tunnel_routes, so those
-- reports became resource_kind='route' with resource_name=route_<uuid> and no machine.
-- Resolve them through native_usage_authorities first, then control_routes -> user_machines, and
-- never store a raw route id as resource_name when nothing matches.
SET lock_timeout = '5s';
-- +goose StatementBegin
DROP FUNCTION IF EXISTS paperboat.record_edge_bandwidth(text,text,text,text,text,bigint,text,bigint,timestamptz,timestamptz);
CREATE FUNCTION paperboat.record_edge_bandwidth(p_operation text,p_workspace text,p_actor text,p_node text,p_route text,p_revision bigint,p_direction text,p_bytes bigint,p_start timestamptz,p_end timestamptz,p_authority text)
 RETURNS void LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 PERFORM paperboat.record_bandwidth('edge:'||p_operation,r.workspace,
  r.resource_kind,r.resource_id,r.resource_name,'',coalesce(r.machine_id,''),coalesce(r.machine_name,''),
  'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
  p_node,coalesce(paperboat.node_name_v1(p_node,CASE WHEN r.workspace LIKE 'team:%' THEN 'team' ELSE 'account' END,split_part(r.workspace,':',2)),p_node),
  CASE WHEN p_direction='ingress' THEN p_bytes ELSE 0 END,CASE WHEN p_direction='egress' THEN p_bytes ELSE 0 END,p_start,p_end,p_actor)
 FROM (SELECT
   CASE WHEN p.id IS NOT NULL THEN 'preview'
        WHEN t.id IS NOT NULL THEN 'tunnel'
        WHEN na.access_session_id IS NOT NULL THEN na.resource_kind
        WHEN cm.id IS NOT NULL THEN 'machine'
        ELSE 'route' END AS resource_kind,
   coalesce(p.id,t.id,na.resource_id,cm.id,p_route) AS resource_id,
   CASE WHEN p.id IS NOT NULL THEN p.endpoint
        WHEN t.id IS NOT NULL THEN t.name
        WHEN na.access_session_id IS NOT NULL THEN na.resource_name
        WHEN cm.id IS NOT NULL THEN cm.alias
        ELSE '' END AS resource_name,
   CASE WHEN p.id IS NOT NULL THEN m.id
        WHEN t.id IS NOT NULL THEN m.id
        WHEN na.access_session_id IS NOT NULL THEN na.machine_id
        WHEN cm.id IS NOT NULL THEN cm.id
        ELSE '' END AS machine_id,
   CASE WHEN p.id IS NOT NULL THEN m.alias
        WHEN t.id IS NOT NULL THEN m.alias
        WHEN na.access_session_id IS NOT NULL THEN na.machine_name
        WHEN cm.id IS NOT NULL THEN cm.alias
        ELSE '' END AS machine_name,
   coalesce(p_workspace,
        CASE WHEN p.id IS NOT NULL THEN coalesce('team:'||p.owner_team_id,'personal:'||p.account_id)
             WHEN t.id IS NOT NULL THEN coalesce('team:'||t.owner_team_id,'personal:'||t.account_id)
             WHEN na.access_session_id IS NOT NULL THEN na.workspace_id
             WHEN cm.id IS NOT NULL THEN coalesce('team:'||cm.owner_team_id,'personal:'||cm.user_id) END) AS workspace
  FROM (SELECT 1) one
  LEFT JOIN LATERAL (SELECT e.preview_lease_id AS preview_id FROM paperboat.endpoint_routes er JOIN paperboat.endpoints e ON e.id=er.endpoint_id AND e.kind='preview' WHERE er.id=p_route AND er.revision=p_revision LIMIT 1) pa ON true
  LEFT JOIN paperboat.preview_leases p ON p.id=pa.preview_id
  LEFT JOIN paperboat.tunnel_routes tr ON tr.id=p_route
  LEFT JOIN paperboat.tunnels t ON t.id=tr.tunnel_id AND p.id IS NULL
  LEFT JOIN paperboat.user_machines m ON m.id=coalesce(p.owner_machine_id,t.created_by_host_id)
  LEFT JOIN paperboat.native_usage_authorities na ON nullif(p_authority,'') IS NOT NULL AND na.access_session_id=p_authority AND p.id IS NULL AND t.id IS NULL
  LEFT JOIN paperboat.control_routes cr ON cr.id=p_route AND p.id IS NULL AND t.id IS NULL AND na.access_session_id IS NULL
  LEFT JOIN paperboat.user_machines cm ON cm.environment_id=cr.environment_id) r
 LEFT JOIN paperboat.selfhost_installations i ON i.node_id=p_node
 LEFT JOIN paperboat.control_tunnel_nodes n ON n.id=p_node
 WHERE r.workspace IS NOT NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
