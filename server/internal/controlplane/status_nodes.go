package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
)

// StatusNode is one role of one managed node as the public status page checks it. Role is "edge" or "relay"; a node
// with both roles is two items. Name parts come from the operator: the region's display name and the node's name.
// Hosts leave the server only through the status-token route (httpapi/status_nodes.go), never to a user.
type StatusNode struct {
	ID         string `json:"id"`
	Role       string `json:"role"`
	Region     string `json:"region"`
	RegionName string `json:"region_name"`
	Name       string `json:"name"`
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
SELECT DISTINCT n.id, role, r.id, r.display_name, coalesce((SELECT max(v.name) FROM selfhost_installations o JOIN selfhost_servers v ON v.server_id=o.server_id WHERE o.node_id=n.id AND o.state='active'),''), n.endpoint_host, n.endpoint_tcp_port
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
		if err := rows.Scan(&v.ID, &v.Role, &v.Region, &v.RegionName, &v.Name, &v.Host, &v.TCPPort); err != nil {
			return nil, fmt.Errorf("list status nodes: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// StatusMachine is one machine Paperboat runs, as the operators' problems page watches it: how long ago its pbh last
// checked in with its usage (or how long ago it was enrolled, when it never did), and the nodes on it. Its name is the
// region and the name an operator gave it, never a host name or address.
type StatusMachine struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Nodes      []string        `json:"nodes"`
	AgeSeconds int64           `json:"age_seconds"`
	Usage      json.RawMessage `json:"usage"`
}

// ListStatusMachines lists every managed machine that is not retired, from its enrolment on. An edge and a relay installed
// together are two nodes with one installation key, and one of them reports for the machine.
func (s *EdgeService) ListStatusMachines(ctx context.Context) ([]StatusMachine, error) {
	rows, err := s.store.SQL().QueryContext(ctx, `
SELECT min(n.id), concat_ws(' · ', r.display_name, nullif(max(v.name),'')), to_json(array_agg(DISTINCT n.id ORDER BY n.id)),
  greatest(0, extract(epoch FROM now()-coalesce(max(u.reported_at), min(i.created_at))))::bigint,
  coalesce((array_agg(u.usage ORDER BY u.reported_at DESC) FILTER (WHERE u.usage IS NOT NULL))[1], '{}')
FROM selfhost_installations i
JOIN control_tunnel_nodes n ON n.id=i.node_id AND n.state<>'retired'
JOIN operator_regions r ON r.id=n.region
LEFT JOIN selfhost_servers v ON v.server_id=i.server_id
LEFT JOIN managed_host_usage u ON u.node_id=n.id
WHERE i.scope_kind='global' AND i.state='active' AND i.claim_complete
GROUP BY i.installation_public_key, r.id, r.display_name
ORDER BY 1 LIMIT $1`, maxStatusNodes)
	if err != nil {
		return nil, fmt.Errorf("list status machines: %w", err)
	}
	defer rows.Close()
	out := []StatusMachine{}
	for rows.Next() {
		var v StatusMachine
		var nodes, usage []byte
		if err := rows.Scan(&v.ID, &v.Name, &nodes, &v.AgeSeconds, &usage); err != nil {
			return nil, fmt.Errorf("list status machines: %w", err)
		}
		if err := json.Unmarshal(nodes, &v.Nodes); err != nil {
			return nil, fmt.Errorf("list status machines: %w", err)
		}
		v.Usage = usage
		out = append(out, v)
	}
	return out, rows.Err()
}
