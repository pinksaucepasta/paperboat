package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// One hosted tool call, in order: the per-account in-flight cap; the tool's tier against what the person granted THIS
// authorization (read on every request, so turning a toolset off applies to the next call); for a risky tool the
// person's approval of exactly these arguments; the replay of the API routes with the one write scope of the tool's
// toolset; and an audit event for the call however it ended (mcpauth.ToolCall: never the arguments or output).

// mcpCalls is the policy every hosted tool call passes through.
type mcpCalls struct {
	agents        MCPAgents
	consoleOrigin string
	maxInFlight   int

	mu       sync.Mutex
	inFlight map[string]int // per account, on this server
}

func (c *mcpCalls) acquire(user string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight[user] >= c.maxInFlight {
		return false
	}
	c.inFlight[user]++
	return true
}

func (c *mcpCalls) release(user string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight[user]--; c.inFlight[user] <= 0 {
		delete(c.inFlight, user)
	}
}

// refusal is a call stopped before it ran: a stable code for the log and the words the agent shows the person.
type refusal struct{ code, message string }

func (c *mcpCalls) handler(tool mcpcatalog.Tool, run hostedMCPTool, routes http.Handler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		p, ok := principalFromContext(ctx)
		if !ok || !p.MCP || p.MCPGrant == nil {
			return nil, errors.New("the MCP caller's identity is missing from the request")
		}
		grant := *p.MCPGrant
		call := mcpauth.ToolCall{ConsentID: grant.ConsentID, ClientName: grant.ClientName, Tool: tool.Name, Source: "hosted", Outcome: "error"}
		start := time.Now()
		// The SDK may call tool handlers outside net/http's per-request recovery, where a panic would end the
		// process (netbird mcpapi/dispatch.go serveContained).
		defer func() {
			if rec := recover(); rec != nil {
				supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp", "tool", "mcp_tool_panic", fmt.Errorf("hosted MCP tool %s panic: %v", tool.Name, rec))
				result, err, call.Outcome = mcpToolError("the tool failed with an internal error"), nil, "error"
			}
			call.DurationMS = time.Since(start).Milliseconds()
			c.record(ctx, grant.User.ID, call)
		}()
		if !c.acquire(grant.User.ID) {
			call.Outcome, call.Reason = "denied", "too_many_calls"
			return mcpToolError(fmt.Sprintf("Too many tool calls are running for this account at once (the limit is %d). Wait for one to finish and call again.", c.maxInFlight)), nil
		}
		defer c.release(grant.User.ID)
		args, err := tool.Arguments(req.Params.Arguments)
		if err != nil {
			return mcpToolError(err.Error()), nil
		}
		scopes, refused := c.authorize(ctx, grant, tool, args)
		if refused != nil {
			call.Outcome, call.Reason = "denied", refused.code
			return mcpToolError(refused.message), nil
		}
		p.Client = &auth.ClientPrincipal{User: p.User, Scopes: scopes}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(tool.TimeoutSeconds)*time.Second)
		defer cancel()
		out, err := run.run(ctx, mcpReplay(routes, p, argString(args, "workspace")), args)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				call.Outcome = "timeout"
			}
			return mcpToolError(err.Error()), nil
		}
		text, err := marshalMCPResult(out)
		if err != nil {
			return nil, err
		}
		call.Outcome = "ok"
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	}
}

// authorize decides whether the call may run and with which scopes: the read scopes, plus the toolset's write scope
// for a write tool the person granted this authorization. A risky tool also consumes the person's approval.
func (c *mcpCalls) authorize(ctx context.Context, grant mcpauth.Grant, tool mcpcatalog.Tool, args map[string]any) ([]string, *refusal) {
	tier := tool.Tier()
	if tier == mcpcatalog.TierRead {
		return mcpScopes, nil
	}
	if !slices.Contains(grant.WriteToolsets, tool.Toolset) {
		who := "this AI agent"
		if grant.ClientName != "" {
			who = grant.ClientName
		}
		return nil, &refusal{"toolset_not_granted", fmt.Sprintf("%s changes your Paperboat account, and %s may not change %s yet. "+
			"Ask the person to allow it: open %s/settings/agents, choose %s and turn on %q. Then call again.", tool.Name, who, tool.Toolset, c.consoleOrigin, who, tool.Toolset)}
	}
	scope, ok := mcpToolsetScopes[tool.Toolset]
	if !ok || c.agents == nil {
		return nil, &refusal{"toolset_not_hosted", tool.Name + " is not available on the hosted server; run it from `pb mcp` on your own machine."}
	}
	if tier == mcpcatalog.TierRisky {
		if refused := c.approve(ctx, grant, tool, args); refused != nil {
			return nil, refused
		}
	}
	return append(slices.Clone(mcpScopes), scope), nil
}

// approve asks for the person's approval of this exact call. The first call creates it and is refused with the
// console link; once the person approved, the same call runs once.
func (c *mcpCalls) approve(ctx context.Context, grant mcpauth.Grant, tool mcpcatalog.Tool, args map[string]any) *refusal {
	status, id, err := c.agents.Gate(ctx, grant, tool.Name, args)
	switch {
	case errors.Is(err, mcpauth.ErrTooManyApprovals):
		return &refusal{"too_many_approvals", "Too many calls are already waiting for the person's approval. Ask them to approve or deny those at " + c.consoleOrigin + "/settings/agents, then call again."}
	case err != nil:
		return &refusal{"approval_unavailable", "Could not check the approval for this call: " + err.Error()}
	}
	switch status {
	case mcpauth.GateApproved:
		return nil
	case mcpauth.GateDenied:
		return &refusal{"approval_denied", "The person denied this call. Do not repeat it; ask them what they want instead."}
	}
	return &refusal{"approval_required", fmt.Sprintf("%s needs the person's approval, which you cannot give. Ask them to open %s/settings/agents/approvals/%s, "+
		"check the call and approve it. Then call %s again with exactly the same arguments; an approval works once.", tool.Name, c.consoleOrigin, id, tool.Name)}
}

// record audits the call. It outlives the request (a client that hung up still ran its call), and a failure is
// reported to support rather than failing a call that already ran.
func (c *mcpCalls) record(ctx context.Context, userID string, call mcpauth.ToolCall) {
	if c.agents == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.agents.RecordToolCall(ctx, userID, call); err != nil {
		supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp", "tool_audit", "mcp_tool_audit_failed", err)
	}
}
