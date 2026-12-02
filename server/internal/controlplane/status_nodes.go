package controlplane

import (
	"context"
	"fmt"
)

// StatusNode is one role of one managed node as the public status page checks it. Role is "edge" or "relay"; a node
// with both roles is two items. Name parts come from the operator: the region's display name and the node's site label.
// Hosts leave the server only through the status-token route (httpapi/status_nodes.go), never to a user.
type StatusNode struct {
	ID         string `json:"id"`
	Role       string `json:"role"`
	Region     string `json:"region"`
	RegionName string `json:"region_name"`
	Site       string `json:"site"`
	Host       string `json:"host"`
	TCPPort    int32  `json:"tcp_port"`
}

const maxStatusNodes = 200

// ListStatusNodes lists the managed (operator-claimed, global) edge and relay roles in enabled regions that the page
// should show: ready, or offline (a node that missed its heartbeat stays listed so it reads red). A node that is not yet
// ready after enrolment (or with no endpoint yet), draining, retired or in a disabled region is not listed, so enrolling or removing a node in the
// panel adds or removes its status unit by itself (prior art: tailscale cmd/derpprobe probes the nodes of the DERP map).
func (s *EdgeService) ListStatusNodes(ctx context.Context) ([]StatusNode, error) {
	rows, err := s.store.SQL().QueryContext(ctx, `
SELECT DISTINCT n.id, role, r.id, r.display_name, coalesce(n.site,''), n.endpoint_host, n.endpoint_tcp_port
FROM control_tunnel_nodes n
JOIN managed_node_authority m ON m.node_id=n.id AND m.retired_at IS NULL
JOIN operator_regions r ON r.id=m.region_id AND r.enabled
CROSS JOIN LATERAL unnest(n.roles) AS role
WHERE n.state IN ('ready','offline') AND n.drain_deadline IS NULL AND role IN ('edge','relay')
  AND n.endpoint_host IS NOT NULL AND n.endpoint_tcp_port IS NOT NULL
ORDER BY r.id, n.id, role LIMIT $1`, maxStatusNodes)
	if err != nil {
		return nil, fmt.Errorf("list status nodes: %w", err)
	}
	defer rows.Close()
	out := []StatusNode{}
	for rows.Next() {
		var v StatusNode
		if err := rows.Scan(&v.ID, &v.Role, &v.Region, &v.RegionName, &v.Site, &v.Host, &v.TCPPort); err != nil {
			return nil, fmt.Errorf("list status nodes: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
