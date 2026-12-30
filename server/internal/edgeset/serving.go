package edgeset

// ServingNodes is the one definition of which managed edges serve: every live one of an enabled region. The DNS names list them (app
// edge_wildcard_dns.go, selfhost.NodeNames), and each machine holds carriers to some of them (migration 1230, machine_edge_nodes_v1);
// a node that holds no carrier for a visitor passes them on to one that does (edge/internal/forward). Columns: id, region, rank
// (1-based within the region, by node id). Liveness (ready, not draining, heartbeat, registration) is part of the definition, and so
// is verified public ingress; each consumer adds its own further checks.
// Prior art: headscale builds one DERP map for every client from the live node list (hscontrol/derp/derp.go).
const ServingNodes = `(SELECT n.id,n.region,row_number() OVER (PARTITION BY n.region ORDER BY n.id) AS rank
FROM paperboat.control_tunnel_nodes n
JOIN paperboat.managed_node_authority m ON m.node_id=n.id AND m.retired_at IS NULL
JOIN paperboat.operator_regions r ON r.id=m.region_id AND r.enabled
WHERE n.state='ready' AND n.ready AND n.drain_deadline IS NULL AND n.roles @> ARRAY['edge']::text[]
 AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
 AND n.public_ingress_verified_at IS NOT NULL AND (n.public_ingress_ipv4 IS NOT NULL OR n.public_ingress_ipv6 IS NOT NULL))`
