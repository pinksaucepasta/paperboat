package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	mcpsdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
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

// mcpScopes are what every hosted MCP call may do on the routes it replays: read. A write tool adds the one scope of
// its toolset (mcpToolsetScopes) for that call only, and only when the person granted that toolset to this
// authorization; every other replay that reached a mutating route is refused by that route's requireScope.
var mcpScopes = []string{"machines:read", "previews:read", "tunnels:read"}

// mcpToolsetScopes maps a write toolset to the scope of the routes its tools replay (the scope the pb command's own
// route demands of a CLI login).
var mcpToolsetScopes = map[string]string{
	"machines": "machines:connect", "sessions": "machines:connect", "teams": "machines:connect",
	"tunnels": "tunnels:write", "domains": "tunnels:write", "previews": "previews:write",
}

const mcpInstructions = "Paperboat gives you access to the user's machines, previews and tunnels. This hosted server " +
	"reads Paperboat's own records. Running commands, terminals, file transfers and every change need `pb mcp` on the " +
	"user's own machine."

// MCPTokenVerifier checks a hosted MCP access token (mcpauth.Verifier).
type MCPTokenVerifier interface {
	Verify(ctx context.Context, token string) (mcpauth.Claims, error)
}

// MCPAuthorizer maps checked claims to the account they act for and what the person allowed this authorization to
// change, per request (mcpauth.Authorizer).
type MCPAuthorizer interface {
	Grant(ctx context.Context, claims mcpauth.Claims) (mcpauth.Grant, error)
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
	registerMCPEndpoint(mux, opts, routes)
	if opts.MCPAgents != nil && opts.Auth != nil {
		registerMCPAgentRoutes(mux, opts, opts.MCPAgents)
	}
}

func registerMCPEndpoint(mux *http.ServeMux, opts Options, routes http.Handler) {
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
	calls := &mcpCalls{agents: opts.MCPAgents, consoleOrigin: config.NormalizeIssuer(opts.Config.HTTP.BrowserLoginOrigin),
		maxInFlight: opts.Config.MCP.MaxInFlightCalls, inFlight: map[string]int{}}
	server := newMCPServer(routes, calls)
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
	rate := ratelimit.New(limits.MCPCallsPerMinute, limits.MCPCallsBurst, limits.MaxClients)
	endpoint := mcpAuthenticate(opts, failures, rate, rejectMCPBatches(opts.MCPAgents, handler))
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		mux.Handle(method+" "+mcpPath, endpoint)
	}
}

// mcpAuthenticate accepts only an AuthKit access token issued for this endpoint, for an active account whose
// authorization has not ended. No other credential (browser session, CLI or API token) is accepted here, and the
// principal it sets exists only inside this request: an MCP token works on /v1/mcp alone.
func mcpAuthenticate(opts Options, failures, rate *ratelimit.Limiter, next http.Handler) http.Handler {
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
		var grant mcpauth.Grant
		if err == nil {
			// Limited per signed-in WorkOS user before any database work: AuthKit takes open sign-ups, so a validly
			// signed token is no proof of a Paperboat account.
			if ok, wait := rate.Allow("mcp-sub:" + claims.Subject); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
				writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Too many MCP requests. Wait a moment and try again.")
				return
			}
			grant, err = opts.MCPAuthorizer.Grant(r.Context(), claims)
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
		bindSupportOwner(r.Context(), grant.User.ID)
		client := auth.ClientPrincipal{User: grant.User, Scopes: mcpScopes}
		ctx := context.WithValue(r.Context(), authContextKey{}, principal{User: grant.User, Client: &client, MCP: true, MCPGrant: &grant})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// rejectMCPBatches refuses JSON-RPC batches: MCP dropped them, and one would run many tool calls for one rate-limited
// request (netbird mcpapi/server.go rejectBatches). The stateless endpoint sees the client's name only in its
// initialize request, so that request's clientInfo.name is stored on the authorization for the console and the log.
func rejectMCPBatches(agents MCPAgents, next http.Handler) http.Handler {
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
		if p, ok := principalFromContext(r.Context()); ok && agents != nil && p.MCPGrant != nil {
			var msg struct {
				Method string `json:"method"`
				Params struct {
					ClientInfo struct {
						Name string `json:"name"`
					} `json:"clientInfo"`
				} `json:"params"`
			}
			if json.Unmarshal(body, &msg) == nil && msg.Method == "initialize" && msg.Params.ClientInfo.Name != "" {
				if err := agents.RecordClientName(r.Context(), p.MCPGrant.ConsentID, msg.Params.ClientInfo.Name); err != nil {
					supportreport.CaptureFromContext(r.Context(), "paperboat-server", "mcp", "client_name", "mcp_client_name_failed", err)
				}
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

// newMCPServer serves every catalog tool that is not local-only. A catalog tool without a hosted implementation
// is caught by TestHostedMCPToolsMatchTheCatalog; here it stops the server at start.
func newMCPServer(routes http.Handler, calls *mcpCalls) *mcp.Server {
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
		server.AddTool(tool.MCP(), calls.handler(tool, run, routes))
	}
	return server
}

func mcpToolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}
