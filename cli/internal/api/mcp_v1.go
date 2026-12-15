package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/mcpgate"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// An MCP server is a tunnel that publishes one (pb mcp publish): the server id is the tunnel id.
type (
	MCP           = tunnelv1.MCP
	MCPServer     = tunnelv1.MCPServer
	MCPServerPage = tunnelv1.MCPServerPage
)

// validateMCP checks what a create or a response says about an MCP server: an absolute path and a valid allowlist.
func validateMCP(m *MCP) error {
	if !strings.HasPrefix(m.Path, "/") || len(m.Path) > 512 || strings.ContainsAny(m.Path, "\x00\r\n \t?#") {
		return errors.New("MCP path must start with / and have no query or fragment")
	}
	return mcpgate.ValidTools(m.AllowedTools)
}

func validateMCPServer(s MCPServer) error {
	if s.Schema != tunnelv1.MCPServerSchema || !validTunnelID(s.ID) || !tunnelNamePatternV1.MatchString(s.Name) || !validTunnelETag(s.ETag) ||
		!validTunnelID(s.MachineID) || s.OriginPort < 1 || s.OriginPort > 65535 || validateMCP(&MCP{Path: s.Path, AllowedTools: s.AllowedTools}) != nil {
		return ErrUnsafeTunnelResponse
	}
	return nil
}

// ListMCPServersV1 lists the MCP servers the caller may use. filters carries q and machine_id.
func (c *Client) ListMCPServersV1(ctx context.Context, cursor string, limit int, filters url.Values) (MCPServerPage, error) {
	q, err := pageQuery(cursor, limit)
	if err != nil {
		return MCPServerPage{}, err
	}
	values, _ := url.ParseQuery(strings.TrimPrefix(q, "?"))
	for _, key := range []string{"q", "machine_id"} {
		if value := filters.Get(key); value != "" {
			values.Set(key, value)
		}
	}
	var out MCPServerPage
	err = c.doTunnelRequest(ctx, http.MethodGet, "/v1/mcp-servers?"+values.Encode(), nil, &out, nil, nil)
	if err != nil {
		return MCPServerPage{}, err
	}
	if len(out.Items) > limit || out.Total < 0 || !validNextCursor(out.NextCursor) {
		return MCPServerPage{}, ErrUnsafeTunnelResponse
	}
	for _, server := range out.Items {
		if err := validateMCPServer(server); err != nil {
			return MCPServerPage{}, err
		}
	}
	return out, nil
}

func (c *Client) GetMCPServerV1(ctx context.Context, id string) (MCPServer, error) {
	path, err := tunnelPath("mcp-servers", id)
	if err != nil {
		return MCPServer{}, err
	}
	var out MCPServer
	var headers http.Header
	// The ETag is the OCC token: ask for the identity representation so a proxy cannot weaken it.
	err = c.doTunnelRequest(ctx, http.MethodGet, path, nil, &out, http.Header{"Accept-Encoding": []string{"identity"}}, &headers)
	if err == nil {
		err = validateMCPServer(out)
	}
	if err == nil && out.ID != id {
		err = ErrUnsafeTunnelResponse
	}
	if err == nil {
		err = responseETag(headers, out.ETag)
	}
	return out, err
}

// SetMCPAllowedToolsV1 replaces a server's tool allowlist: nil allows every tool, an empty list none.
func (c *Client) SetMCPAllowedToolsV1(ctx context.Context, id, etag, key string, allowed []string) (MCPServer, error) {
	if err := mcpgate.ValidTools(allowed); err != nil {
		return MCPServer{}, err
	}
	path, err := tunnelPath("mcp-servers", id)
	if err != nil {
		return MCPServer{}, err
	}
	headers, err := requiredTunnelMutationHeaders(etag, key)
	if err != nil {
		return MCPServer{}, err
	}
	var out MCPServer
	err = c.doTunnelRequest(ctx, http.MethodPatch, path, struct {
		AllowedTools []string `json:"allowed_tools"`
	}{allowed}, &out, headers, nil)
	if err == nil && (validateMCPServer(out) != nil || out.ID != id) {
		err = ErrUnsafeTunnelResponse
	}
	return out, err
}
