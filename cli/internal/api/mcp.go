package api

import (
	"context"
	"net/http"
)

// MCPToolCall is the activity record of one tool call `pb mcp` ran on this machine: which tool, which agent, how it
// ended and how long it took. Never the arguments or the output.
type MCPToolCall struct {
	Tool       string `json:"tool"`
	ClientName string `json:"client_name,omitempty"`
	Outcome    string `json:"outcome"`
	DurationMS int64  `json:"duration_ms"`
}

// ReportMCPToolCall records a local MCP tool call in the person's activity log, next to the calls the hosted MCP
// server records.
func (c *Client) ReportMCPToolCall(ctx context.Context, call MCPToolCall) error {
	return c.do(ctx, http.MethodPost, "/v1/mcp-tool-calls", call, nil)
}
