-- +goose Up
-- An edge reports running totals, so its counter row alone says what is new: a replayed or older report is not above it and
-- counts nothing. The receipt per report (890 bytes, 1.37 million rows on live, 2026-12-23) repeated the counter, the
-- report's bandwidth row and an operation id the edge derives from both. Reports are recorded without one now.
-- control_usage_receipts and project_edge_bandwidth stay for the server this release replaces; the next release drops them.
SET LOCAL lock_timeout = '5s';

-- project_edge_bandwidth (746) for a report instead of its receipt. The payer is the admission's; without one, the owner of
-- the preview or tunnel.
-- +goose StatementBegin
CREATE FUNCTION paperboat.record_edge_bandwidth(p_operation text,p_workspace text,p_actor text,p_node text,p_route text,p_revision bigint,p_direction text,p_bytes bigint,p_start timestamptz,p_end timestamptz)
 RETURNS void LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
 PERFORM paperboat.record_bandwidth('edge:'||p_operation,r.workspace,
 CASE WHEN r.preview_id IS NOT NULL THEN 'preview' WHEN r.tunnel_id IS NOT NULL THEN 'tunnel' ELSE 'route' END,
 coalesce(r.preview_id,r.tunnel_id,p_route),coalesce(r.name,p_route),'',coalesce(m.id,''),coalesce(m.alias,''),
 'edge',CASE WHEN i.scope_kind IN ('account','team') THEN 'self_hosted' WHEN n.id IS NOT NULL THEN 'managed' ELSE 'unknown' END,
 p_node,coalesce(i.name,p_node),CASE WHEN p_direction='ingress' THEN p_bytes ELSE 0 END,CASE WHEN p_direction='egress' THEN p_bytes ELSE 0 END,p_start,p_end,p_actor)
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
DROP FUNCTION paperboat.record_edge_bandwidth(text,text,text,text,text,bigint,text,bigint,timestamptz,timestamptz);
