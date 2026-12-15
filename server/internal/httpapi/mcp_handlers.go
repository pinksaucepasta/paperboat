package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	mcpsdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// The hosted MCP endpoint: Streamable HTTP, stateless, JSON responses, at /v1/mcp on this server. WorkOS AuthKit is
// the authorization server; this server is the resource server (RFC 9728 metadata, 401 challenges, token checks).
//
// Prior art: NetBird serves its MCP endpoint on the management server the same way (stateless + JSON responses,
// batches refused, each tool replaying REST operations in-process: netbird
// management/internals/modules/mcpapi/server.go, dispatch.go); Coder serves RFC 9728 metadata for its remote MCP
// (https://coder.com/docs/ai-coder/mcp-server).

const mcpPath = "/v1/mcp"

// mcpScopes are what a hosted MCP call may do on the routes it replays: read only. A replay that reached a
// mutating route would be refused by that route's requireScope.
var mcpScopes = []string{"machines:read", "previews:read", "tunnels:read"}

const mcpInstructions = "Paperboat gives you access to the user's machines, previews and tunnels. This hosted server " +
	"reads Paperboat's own records. Running commands, terminals, file transfers and every change need `pb mcp` on the " +
	"user's own machine."

// MCPTokenVerifier checks a hosted MCP access token (mcpauth.Verifier).
type MCPTokenVerifier interface {
	Verify(ctx context.Context, token string) (mcpauth.Claims, error)
}

// MCPAuthorizer maps checked claims to the account they act for, per request (mcpauth.Authorizer).
type MCPAuthorizer interface {
	Authorize(ctx context.Context, claims mcpauth.Claims) (auth.User, error)
}

// MCPResource is the endpoint's canonical URL: the resource the tokens are issued for (RFC 8707 / 9728).
func MCPResource(cfg config.Config) string {
	return config.NormalizeIssuer(cfg.HTTP.PublicBaseURL) + mcpPath
}

func mcpMetadataURL(cfg config.Config) string {
	return config.NormalizeIssuer(cfg.HTTP.PublicBaseURL) + "/.well-known/oauth-protected-resource" + mcpPath
}

// registerMCPRoutes mounts the metadata and the endpoint. routes is the router the tools replay requests on.
func registerMCPRoutes(mux *http.ServeMux, opts Options, routes http.Handler) {
	metadata := mcpsdkauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               MCPResource(opts.Config),
		AuthorizationServers:   []string{strings.TrimRight(strings.TrimSpace(opts.Config.MCP.AuthorizationServer), "/")},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Paperboat",
	})
	// RFC 9728 places the document under the resource's path; some clients ask at the root first.
	for _, path := range []string{"/.well-known/oauth-protected-resource" + mcpPath, "/.well-known/oauth-protected-resource"} {
		mux.Handle("GET "+path, metadata)
		mux.Handle("OPTIONS "+path, metadata)
	}
	server := newMCPServer(routes)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// The SDK refuses a public Host on a loopback connection (DNS rebinding of a local server). Every call here
		// carries its token in a header, which a rebound page cannot obtain, and the proxy in front connects over loopback.
		DisableLocalhostProtection:   true,
		PropagateRequestCancellation: true,
	})
	limits := opts.Config.RateLimits
	failures := ratelimit.New(limits.TokenFailuresPerMinute, limits.TokenFailuresBurst, limits.MaxClients)
	calls := ratelimit.New(limits.MCPCallsPerMinute, limits.MCPCallsBurst, limits.MaxClients)
	endpoint := mcpAuthenticate(opts, failures, calls, rejectMCPBatches(handler))
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		mux.Handle(method+" "+mcpPath, endpoint)
	}
}

// mcpAuthenticate accepts only an AuthKit access token issued for this endpoint, for an active account whose
// authorization has not ended. No other credential (browser session, CLI or API token) is accepted here, and the
// principal it sets exists only inside this request: an MCP token works on /v1/mcp alone.
func mcpAuthenticate(opts Options, failures, calls *ratelimit.Limiter, next http.Handler) http.Handler {
	challenge := fmt.Sprintf("Bearer resource_metadata=%q", mcpMetadataURL(opts.Config))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			// RFC 6750 §3.1: a request without credentials gets the challenge without an error code.
			w.Header().Set("WWW-Authenticate", challenge)
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Sign in to Paperboat from your MCP client.")
			return
		}
		network := "mcp:" + resolvedRequestNetwork(r)
		if ok, wait := failures.Check(network); !ok {
			writeRateLimited(w, r, wait)
			return
		}
		claims, err := opts.MCPVerifier.Verify(r.Context(), token)
		var user auth.User
		if err == nil {
			user, err = opts.MCPAuthorizer.Authorize(r.Context(), claims)
		}
		switch {
		case errors.Is(err, mcpauth.ErrInvalidToken) || errors.Is(err, mcpauth.ErrAuthorizationEnded):
			failures.Allow(network)
			w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_token"`)
			writeError(w, r, http.StatusUnauthorized, "invalid_token", "The access token is expired, revoked or not issued for this server. Sign in again from your MCP client.")
			return
		case errors.Is(err, mcpauth.ErrNoAccount):
			writeError(w, r, http.StatusForbidden, "account_unavailable", "This sign-in has no active Paperboat account. Sign in at the Paperboat console first, then connect again.")
			return
		case errors.Is(err, mcpauth.ErrKeysUnavailable):
			// mcpauth reports the failing key fetch once per run of failures, so no report per request here.
			writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Sign-in checks are temporarily unavailable. Retry in a minute.")
			return
		case err != nil:
			writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Sign-in checks are temporarily unavailable. Retry in a minute.", err)
			return
		}
		if ok, wait := calls.Allow("mcp-user:" + user.ID); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
			writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Too many MCP requests. Wait a moment and try again.")
			return
		}
		bindSupportOwner(r.Context(), user.ID)
		client := auth.ClientPrincipal{User: user, Scopes: mcpScopes}
		ctx := context.WithValue(r.Context(), authContextKey{}, principal{User: user, Client: &client, MCP: true})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// rejectMCPBatches refuses JSON-RPC batches: MCP dropped them, and one would run many tool calls for one rate-limited
// request (netbird mcpapi/server.go rejectBatches).
func rejectMCPBatches(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcp.DefaultMaxRequestBodyBytes))
		if err != nil {
			writeError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "The MCP request is too large or unreadable.")
			return
		}
		if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
			writeError(w, r, http.StatusBadRequest, "batch_unsupported", "JSON-RPC batches are not supported.")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

// newMCPServer serves every catalog tool that is not local-only. A catalog tool without a hosted implementation
// is caught by TestHostedMCPToolsMatchTheCatalog; here it stops the server at start.
func newMCPServer(routes http.Handler) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "paperboat", Title: "Paperboat", Version: buildinfo.Version}, &mcp.ServerOptions{Instructions: mcpInstructions})
	tools, err := mcpcatalog.Tools()
	if err != nil {
		panic(err)
	}
	for _, tool := range tools {
		if tool.LocalOnly {
			continue
		}
		run, ok := hostedMCPTools[tool.Name]
		if !ok {
			panic(fmt.Sprintf("hosted MCP tool %s has no implementation (httpapi/mcp_tools.go)", tool.Name))
		}
		server.AddTool(tool.MCP(), mcpToolHandler(tool, run, routes))
	}
	return server
}

func mcpToolHandler(tool mcpcatalog.Tool, run hostedMCPTool, routes http.Handler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		p, ok := principalFromContext(ctx)
		if !ok || !p.MCP {
			return nil, errors.New("the MCP caller's identity is missing from the request")
		}
		args, err := tool.Arguments(req.Params.Arguments)
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(tool.TimeoutSeconds)*time.Second)
		defer cancel()
		out, err := runContained(ctx, run, mcpReplay(routes, p, argString(args, "workspace")), args)
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		text, err := marshalMCPResult(out)
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	}
}

// runContained runs a hosted tool and turns a panic into an error: the SDK may call tool handlers outside net/http's
// per-request recovery, where a panic would end the process (netbird mcpapi/dispatch.go serveContained).
func runContained(ctx context.Context, run hostedMCPTool, api clientapi.Request, args map[string]any) (out any, err error) {
	defer func() {
		if p := recover(); p != nil {
			supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp", "tool", "mcp_tool_panic", fmt.Errorf("hosted MCP tool panic: %v", p))
			out, err = nil, errors.New("the tool failed with an internal error")
		}
	}()
	return run.run(ctx, api, args)
}

func mcpToolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}
