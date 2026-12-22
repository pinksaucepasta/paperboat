package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// MCPToolCall is the activity record of one tool call `pb mcp` ran on this machine: which tool, which agent, how it
// ended and how long it took. Never the arguments or the output.
type MCPToolCall struct {
	Tool       string `json:"tool"`
	ClientName string `json:"client_name,omitempty"`
	Outcome    string `json:"outcome"`
	DurationMS int64  `json:"duration_ms"`
	// MachineID and TerminalSessionID say which terminal the call read or typed into, if one.
	MachineID         string `json:"machine_id,omitempty"`
	TerminalSessionID string `json:"terminal_session_id,omitempty"`
}

// ReportMCPToolCall records a local MCP tool call in the person's activity log, next to the calls the hosted MCP
// server records.
func (c *Client) ReportMCPToolCall(ctx context.Context, call MCPToolCall) error {
	return c.do(ctx, http.MethodPost, "/v1/mcp-tool-calls", call, nil)
}

// MCPRequest is mcpcatalog.API over this signed-in client: a tool can do what the person can do with pb, no more.
func (c *Client) MCPRequest(ctx context.Context, workspace string, request mcpcatalog.Request) (mcpcatalog.Answer, error) {
	client, err := c.ForWorkspace(workspace)
	if err != nil {
		return mcpcatalog.Answer{}, err
	}
	path := request.Path
	if len(request.Query) > 0 {
		path += "?" + request.Query.Encode()
	}
	headers := http.Header{}
	if request.IfMatch != "" {
		headers.Set("If-Match", request.IfMatch)
	}
	if request.IdempotencyKey != "" {
		headers.Set("Idempotency-Key", request.IdempotencyKey)
	}
	var data json.RawMessage
	var answered http.Header
	err = client.doRequestMeta(ctx, request.Method, path, request.Body, &data, headers, false, &answered)
	var refused *APIError
	if errors.As(err, &refused) {
		message := refused.ServerMessage
		if message == "" {
			message = refused.Message
		}
		return mcpcatalog.Answer{}, &mcpcatalog.Error{Status: refused.Status, Code: refused.Code, Message: message, Problems: refused.Details["errors"]}
	}
	return mcpcatalog.Answer{ETag: answered.Get("ETag"), Data: data}, err
}
