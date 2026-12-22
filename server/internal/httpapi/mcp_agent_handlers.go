package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// The person's side of the hosted MCP endpoint: which AI agents are connected, what each may change, and the
// approvals of its risky calls. Reading and disconnecting are open to the person's CLI and API tokens (they only
// reduce access); every route that GIVES an agent more (write toolsets, approving a call) is the person's own browser
// session with CSRF, so nothing an agent holds (MCP token, CLI login, API token) can turn writes on or approve a call.
// Prior art: Fly's per-area scopes and its mcp-clients revoke page; Tailscale Aperture's approval link; NetBird's
// consent (netbird management/internals/modules/mcpapi/broker.go).

// MCPAgents is the account's AI agents (mcpauth.Authorizer).
type MCPAgents interface {
	List(ctx context.Context, userID string) ([]mcpauth.Client, error)
	SetWriteToolsets(ctx context.Context, userID, id string, toolsets []string) (mcpauth.Client, error)
	Disconnect(ctx context.Context, userID, id string) (mcpauth.Client, error)
	Approval(ctx context.Context, userID, id string) (mcpauth.Approval, error)
	Decide(ctx context.Context, userID, id string, approve bool) (mcpauth.Approval, error)
	Gate(ctx context.Context, g mcpauth.Grant, tool string, arguments json.RawMessage) (mcpauth.GateStatus, string, error)
	RecordClientName(ctx context.Context, consentID, name string) error
	RecordToolCall(ctx context.Context, userID string, c mcpauth.ToolCall) error
}

func registerMCPAgentRoutes(mux *http.ServeMux, opts Options, agents MCPAgents) {
	anyAuth := func(scope string, next http.Handler) http.Handler {
		return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope(scope, next))
	}
	browser := func(next http.Handler) http.Handler { return requireBrowserSession(opts.Auth, mcpBrowserOnly(next)) }
	browserWrite := func(next http.Handler) http.Handler { return browser(requireCSRF(opts.Auth, next)) }
	toolsets := hostedToolsets()
	mux.Handle("GET /v1/mcp-clients", anyAuth("account:read", mcpClientsList(agents)))
	mux.Handle("DELETE /v1/mcp-clients/{id}", anyAuth("account:read", requireCSRF(opts.Auth, mcpNotAgent(mcpClientDisconnect(agents)))))
	mux.Handle("PATCH /v1/mcp-clients/{id}", browserWrite(mcpClientPatch(agents, toolsets)))
	mux.Handle("GET /v1/mcp-approvals/{id}", browser(mcpApprovalGet(agents)))
	mux.Handle("POST /v1/mcp-approvals/{id}/approve", browserWrite(mcpApprovalDecide(agents, true)))
	mux.Handle("POST /v1/mcp-approvals/{id}/deny", browserWrite(mcpApprovalDecide(agents, false)))
	limits := opts.Config.RateLimits
	mux.Handle("POST /v1/mcp-tool-calls", anyAuth("account:read", mcpNotAgent(mcpToolCallReport(agents, ratelimit.New(limits.MCPCallsPerMinute, limits.MCPCallsBurst, limits.MaxClients)))))
}

// mcpNotAgent refuses a hosted MCP caller: the routes it guards are the person's. The replay already refuses these
// paths and an MCP token authenticates on /v1/mcp alone; this keeps either mistake from becoming access.
func mcpNotAgent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := principalFromContext(r.Context()); !ok || p.MCP {
			writeError(w, r, http.StatusForbidden, "agent_refused", "An AI agent cannot use this route.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// mcpBrowserOnly refuses everything but the person's browser session: after requireBrowserSession the principal is a
// session, never a token; this checks it, so a change to the middleware cannot open the route to a token.
func mcpBrowserOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client != nil || p.APIToken != nil || p.MCP || p.Session.ID == "" {
			writeError(w, r, http.StatusForbidden, "browser_session_required", "Sign in to the Paperboat console and do this there; AI agents, CLI logins and API tokens cannot.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostedToolsets are the toolsets a person can allow: those with a hosted tool that needs a scope of its own.
func hostedToolsets() []string {
	var out []string
	for _, tool := range mcpcatalog.Shared() {
		if tool.Scope != "" && !slices.Contains(out, tool.Toolset) {
			out = append(out, tool.Toolset)
		}
	}
	slices.Sort(out)
	return out
}

func mcpClientView(c mcpauth.Client) map[string]any {
	return map[string]any{"id": c.ID, "client_id": c.ClientID, "client_name": c.ClientName, "connected_at": c.ConnectedAt,
		"last_used_at": c.LastUsedAt, "write_toolsets": c.WriteToolsets, "write_updated_at": c.WriteUpdatedAt}
}

func mcpApprovalView(a mcpauth.Approval) map[string]any {
	question := ""
	for _, tool := range mcpcatalog.Shared() {
		if tool.Name == a.Tool {
			question = tool.Ask(a.Arguments)
		}
	}
	return map[string]any{"question": question, "id": a.ID, "mcp_client_id": a.ConsentID, "client_id": a.ClientID, "tool": a.Tool, "arguments": a.Arguments,
		"created_at": a.CreatedAt, "expires_at": a.ExpiresAt, "decided_at": a.DecidedAt, "state": a.State}
}

func mcpAgentUser(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	p, ok := principalFromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return auth.User{}, false
	}
	return p.User, true
}

func writeMCPAgentError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, mcpauth.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "No such AI agent or approval, or it has ended.")
	case errors.Is(err, mcpauth.ErrApprovalState):
		writeError(w, r, http.StatusConflict, "approval_not_pending", "This approval was already decided, used or has expired.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Could not reach the agent records. Retry in a minute.", err)
	}
}

func mcpClientsList(agents MCPAgents) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := mcpAgentUser(w, r)
		if !ok {
			return
		}
		clients, err := agents.List(r.Context(), user.ID)
		if err != nil {
			writeMCPAgentError(w, r, err)
			return
		}
		views := make([]map[string]any, 0, len(clients))
		for _, c := range clients {
			views = append(views, mcpClientView(c))
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"clients": views}})
	}
}

func mcpClientDisconnect(agents MCPAgents) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := mcpAgentUser(w, r)
		if !ok {
			return
		}
		c, err := agents.Disconnect(r.Context(), user.ID, r.PathValue("id"))
		if err != nil {
			writeMCPAgentError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"client": mcpClientView(c)}})
	}
}

// mcpClientPatch stores the toolsets the person chose. Names are checked against the catalog's hosted write
// toolsets, so a typo or a local-only toolset is refused, never stored.
func mcpClientPatch(agents MCPAgents, valid []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := mcpAgentUser(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var in struct {
			WriteToolsets *[]string `json:"write_toolsets"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if in.WriteToolsets == nil || len(*in.WriteToolsets) > len(valid) {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "write_toolsets must list toolsets: "+joinNames(valid)+".")
			return
		}
		for _, name := range *in.WriteToolsets {
			if !slices.Contains(valid, name) {
				writeError(w, r, http.StatusBadRequest, "unknown_toolset", "Unknown toolset. An AI agent can be allowed to change: "+joinNames(valid)+".")
				return
			}
		}
		c, err := agents.SetWriteToolsets(r.Context(), user.ID, r.PathValue("id"), *in.WriteToolsets)
		if err != nil {
			writeMCPAgentError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"client": mcpClientView(c)}})
	}
}

func joinNames(names []string) string {
	out := ""
	for i, n := range names {
		if i > 0 {
			out += ", "
		}
		out += n
	}
	return out
}

func mcpApprovalGet(agents MCPAgents) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := mcpAgentUser(w, r)
		if !ok {
			return
		}
		a, err := agents.Approval(r.Context(), user.ID, r.PathValue("id"))
		if err != nil {
			writeMCPAgentError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"approval": mcpApprovalView(a)}})
	}
}

func mcpApprovalDecide(agents MCPAgents, approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := mcpAgentUser(w, r)
		if !ok {
			return
		}
		a, err := agents.Decide(r.Context(), user.ID, r.PathValue("id"), approve)
		if err != nil {
			writeMCPAgentError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"approval": mcpApprovalView(a)}})
	}
}

// mcpToolName is the form of every tool name: pb has tools of its own that this server does not know.
var mcpToolName = regexp.MustCompile(`^[a-z]+(_[a-z]+){0,5}$`)

// mcpRecordID is the form of a machine or terminal ID in a report, so no text gets into the log that way.
var mcpRecordID = regexp.MustCompile(`^[A-Za-z0-9_-]{0,128}$`)

// mcpToolCallReport records one tool call `pb mcp` ran on the person's machine, so local and hosted calls share one
// trail. It takes no arguments or output, only what the activity log keeps (mcpauth.ToolCall).
func mcpToolCallReport(agents MCPAgents, limiter *ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := mcpAgentUser(w, r)
		if !ok {
			return
		}
		if ok, wait := limiter.Allow("mcp-tool-calls:" + user.ID); !ok {
			writeRateLimited(w, r, wait)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var in struct {
			Tool              string `json:"tool"`
			ClientName        string `json:"client_name"`
			Outcome           string `json:"outcome"`
			DurationMS        *int64 `json:"duration_ms"`
			MachineID         string `json:"machine_id"`
			TerminalSessionID string `json:"terminal_session_id"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if !mcpToolName.MatchString(in.Tool) || len(in.ClientName) > 128 || !slices.Contains([]string{"ok", "error", "denied", "timeout"}, in.Outcome) ||
			in.DurationMS == nil || *in.DurationMS < 0 || *in.DurationMS > int64(24*time.Hour/time.Millisecond) ||
			!mcpRecordID.MatchString(in.MachineID) || !mcpRecordID.MatchString(in.TerminalSessionID) {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Report a tool name, an outcome of ok, error, denied or timeout, a duration up to 24 hours, and IDs as Paperboat gave them.")
			return
		}
		call := mcpauth.ToolCall{ClientName: in.ClientName, Tool: in.Tool, Source: "local", Outcome: in.Outcome, DurationMS: *in.DurationMS,
			MachineID: in.MachineID, TerminalSessionID: in.TerminalSessionID}
		if in.Outcome == "denied" {
			call.Reason = "declined_by_person"
		}
		if err := agents.RecordToolCall(r.Context(), user.ID, call); err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "The activity log could not be written. Retry in a minute.", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
