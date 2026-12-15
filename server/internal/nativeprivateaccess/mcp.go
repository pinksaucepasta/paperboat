package nativeprivateaccess

import (
	"context"
	"encoding/json"
	"strconv"

	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// MCPGate is the tool allowlist a machine applies to a peer-network connection to one of its loopback ports that an
// MCP server publishes (pb mcp connect). AllowedTools nil lets every tool through.
type MCPGate struct {
	ServerID     string                `json:"server_id"`
	AllowedTools tunnelshared.ToolList `json:"allowed_tools"`
}

// MCPGateAt is the gate for a loopback port of machine, or nil when no MCP server publishes it. It is answered with
// every machine-service authorization, so the machine learns it fresh for each connection and lease poll, whichever
// grant authorized the connection. The port is matched on both loopback addresses, and when several MCP servers share
// it a tool passes only if every one of them allows it.
func (r *SQLResolver) MCPGateAt(ctx context.Context, machine string, port int) (*MCPGate, error) {
	rows, err := r.database.QueryContext(ctx, `SELECT s.tunnel_id,s.allowed_tools IS NULL,to_json(coalesce(s.allowed_tools,'{}'))::text FROM paperboat.mcp_servers s
JOIN paperboat.tunnels t ON t.id=s.tunnel_id
WHERE t.created_by_host_id=$1 AND t.deleted_at IS NULL AND t.desired_state<>'deleted' AND EXISTS(SELECT 1 FROM paperboat.tunnel_routes x
 WHERE x.tunnel_id=t.id AND x.protocol='http' AND x.deleted_at IS NULL AND x.origin_address IN ('127.0.0.1:'||$2::text,'[::1]:'||$2::text))
ORDER BY t.created_at,t.id`, machine, strconv.Itoa(port))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gate *MCPGate
	for rows.Next() {
		var id string
		var all bool
		var raw string
		var tools []string
		if err := rows.Scan(&id, &all, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &tools); err != nil {
			return nil, err
		}
		if gate == nil {
			gate = &MCPGate{ServerID: id}
			if !all {
				gate.AllowedTools = append([]string{}, tools...)
			}
			continue
		}
		if !all {
			gate.AllowedTools = intersect(gate.AllowedTools, tools)
		}
	}
	return gate, rows.Err()
}

// intersect keeps the tools of current (nil: every tool) that next also allows.
func intersect(current, next []string) []string {
	if current == nil {
		return append([]string{}, next...)
	}
	out := []string{}
	for _, tool := range current {
		for _, other := range next {
			if tool == other {
				out = append(out, tool)
				break
			}
		}
	}
	return out
}
