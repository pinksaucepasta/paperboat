package edgehttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
)

// The HTTPS path of a published MCP server (the MCP gateway): an agent without pb presents an OAuth access token
// (Authorization: Bearer) that the control plane checks per request; an agent without one gets the MCP spec's 401
// challenge pointing at this edge's protected resource metadata (RFC 9728), which names the authorization server.
// This path terminates TLS here, like a browser preview; pb mcp connect is the end-to-end encrypted path.
// Prior art: the MCP go-sdk's auth.RequireBearerToken challenge; Cloudflare MCP portals put OAuth in front of
// upstream servers at the edge.

// MCPAuthority answers which hosts are MCP servers (control.BrowserAccessClient).
type MCPAuthority interface {
	MCPMetadata(context.Context, string) (control.MCPMetadata, error)
}

const (
	mcpMetadataPath    = "/.well-known/oauth-protected-resource"
	mcpMetadataFresh   = time.Minute
	mcpMetadataEntries = 4096
)

type mcpMetadataEntry struct {
	meta    control.MCPMetadata
	ok      bool
	expires time.Time
}

// mcpMetadataCache remembers, per host, whether it is an MCP server, for a minute, so anonymous requests and metadata
// fetches cost the control plane at most one call per host per minute.
type mcpMetadataCache struct {
	mu      sync.Mutex
	entries map[string]mcpMetadataEntry
}

func (b *BrowserAccess) mcpMetadata(ctx context.Context, host string) (control.MCPMetadata, bool) {
	authority, _ := b.Authority.(MCPAuthority)
	if authority == nil {
		return control.MCPMetadata{}, false
	}
	now := time.Now()
	b.mcp.mu.Lock()
	entry, cached := b.mcp.entries[host]
	b.mcp.mu.Unlock()
	if cached && now.Before(entry.expires) {
		return entry.meta, entry.ok
	}
	lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
	meta, err := authority.MCPMetadata(lookup, host)
	cancel()
	ok := err == nil && meta.AuthorizationServer != "" && meta.Resource != "" && strings.HasPrefix(meta.Path, "/")
	if err != nil && !errors.Is(err, control.ErrBrowserDenied) {
		return control.MCPMetadata{}, false // control unreachable: not cached, the next request asks again
	}
	b.mcp.mu.Lock()
	if b.mcp.entries == nil || len(b.mcp.entries) >= mcpMetadataEntries {
		b.mcp.entries = map[string]mcpMetadataEntry{}
	}
	b.mcp.entries[host] = mcpMetadataEntry{meta: meta, ok: ok, expires: now.Add(mcpMetadataFresh)}
	b.mcp.mu.Unlock()
	return meta, ok
}

// serveMCPMetadata answers GET /.well-known/oauth-protected-resource[/path] on an MCP server's host. It reports
// false when the host is not one (the request then goes the way of any request to a private name).
func (b *BrowserAccess) serveMCPMetadata(w http.ResponseWriter, r *http.Request, host string) bool {
	if r.Method != http.MethodGet || (r.URL.Path != mcpMetadataPath && !strings.HasPrefix(r.URL.Path, mcpMetadataPath+"/")) {
		return false
	}
	meta, ok := b.mcpMetadata(r.Context(), host)
	if !ok {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "max-age=60")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"resource":                 meta.Resource,
		"authorization_servers":    []string{meta.AuthorizationServer},
		"bearer_methods_supported": []string{"header"},
	})
	return true
}

// mcpChallenge is the MCP authorization spec's 401: where the protected resource metadata is, and, when a token was
// presented, that it was not accepted.
func mcpChallenge(w http.ResponseWriter, host string, meta control.MCPMetadata, presented bool) {
	value := `Bearer resource_metadata="https://` + host + mcpMetadataPath + strings.TrimSuffix(meta.Path, "/") + `"`
	if presented {
		value += `, error="invalid_token"`
	}
	w.Header().Set("WWW-Authenticate", value)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"invalid_token","error_description":"Sign in to use this MCP server."}` + "\n"))
}

// mcpBearer is the request's OAuth access token, when it carries one in the Authorization header.
func mcpBearer(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, found := strings.Cut(values[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}
