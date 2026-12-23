package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// One hosted tool call, in order: the per-account in-flight cap; what the person allowed THIS authorization (read on
// every request, so turning a toolset off applies to the next call); for a call that lets more people in or loses
// something for good, the person's approval of exactly these arguments; the replay of the API routes with only the
// tool's own scopes; and an audit event for the call however it ended (mcpauth.ToolCall: never the arguments or output).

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
// link and id are the approval page of a call that waits for the person.
type refusal struct{ code, message, link, id, question string }

func (c *mcpCalls) handler(tool mcpcatalog.Tool, routes, tokenRoutes http.Handler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		p, ok := principalFromContext(ctx)
		token := mcpTokenFrom(ctx)
		byToken := token != nil && p.APIToken != nil
		if !ok || !byToken && (!p.MCP || p.MCPGrant == nil) {
			return nil, errors.New("the MCP caller's identity is missing from the request")
		}
		var grant mcpauth.Grant
		call := mcpauth.ToolCall{Tool: tool.Name, Source: "hosted", Outcome: "error"}
		if byToken {
			grant.User = p.User
			call.ClientName, call.TokenName = token.clientName, p.APIToken.Name
		} else {
			grant = *p.MCPGrant
			call.ConsentID, call.ClientName = grant.ConsentID, grant.ClientName
		}
		start := time.Now()
		// The SDK may call tool handlers outside net/http's per-request recovery, where a panic would end the
		// process (netbird mcpapi/dispatch.go serveContained).
		defer func() {
			if rec := recover(); rec != nil {
				supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp", "tool", "mcp_tool_panic", fmt.Errorf("hosted MCP tool %s panic: %v", tool.Name, rec))
				result, err, call.Outcome = mcpcatalog.ErrorResult("the tool failed with an internal error"), nil, "error"
			}
			call.DurationMS = time.Since(start).Milliseconds()
			c.record(ctx, grant.User.ID, call)
		}()
		refuse := func(why *refusal) (*mcp.CallToolResult, error) {
			call.Outcome, call.Reason = "denied", why.code
			if why.link != "" && mcpCanOpenLinks(req) && len(req.Params.InputResponses) == 0 {
				// The client opens the approval page for the person and repeats the call when they are back.
				return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"approve": &mcp.ElicitParams{Mode: "url", URL: why.link, ElicitationID: why.id,
					Message: "An AI agent needs your approval in the Paperboat console:\n" + why.question}}}, nil
			}
			return mcpcatalog.ErrorResult(why.message), nil
		}
		if !c.acquire(grant.User.ID) {
			return refuse(&refusal{code: "too_many_calls", message: fmt.Sprintf("Too many tool calls are running for this account at once (the limit is %d). Wait for one to finish and call again.", c.maxInFlight)})
		}
		defer c.release(grant.User.ID)
		arguments, err := tool.Arguments(req.Params.Arguments)
		if err != nil {
			return mcpcatalog.ErrorResult(err.Error()), nil
		}
		caller := &mcpcatalog.Caller{}
		if byToken {
			caller.API, caller.Workspace, caller.About = mcpReplay(tokenRoutes, p, token.secret), p.APIToken.Workspace.ID, mcpTokenAbout(p.APIToken)
			if refused := mcpTokenRefusal(ctx, tool, caller, arguments); refused != nil {
				return refuse(refused)
			}
		} else {
			// Reads what the question names, with no more than every agent may read.
			reader := p
			reader.Client = &auth.ClientPrincipal{User: p.User, Scopes: mcpScopes}
			scopes, refused := c.authorize(ctx, grant, tool, &mcpcatalog.Caller{API: mcpReplay(routes, reader, ""), Workspace: "personal"}, arguments)
			if refused != nil {
				return refuse(refused)
			}
			p.Client = &auth.ClientPrincipal{User: p.User, Scopes: scopes}
			ctx = audit.WithAgent(ctx, grant.ConsentID) // what the call changes was done by the agent for the person
			caller.API, caller.Workspace, caller.About = mcpReplay(routes, p, ""), "personal", map[string]any{"you_may_change": grant.WriteToolsets}
		}
		ctx, cancel := context.WithTimeout(ctx, tool.Timeout)
		defer cancel()
		text, err := tool.Run(ctx, caller, arguments)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				call.Outcome = "timeout"
			}
			return mcpcatalog.ErrorResult(err.Error()), nil
		}
		call.Outcome = "ok"
		return mcpcatalog.TextResult(text), nil
	}
}

// mcpCanOpenLinks: the client says with this request that it can show the person a link (URL elicitation).
func mcpCanOpenLinks(req *mcp.CallToolRequest) bool {
	capabilities := req.ClientCapabilities()
	return capabilities != nil && capabilities.Elicitation != nil && capabilities.Elicitation.URL != nil
}

// authorize decides whether the call may run and with which scopes: the read scopes every agent has, plus the tool's own
// when the person allowed this authorization its toolset. Some calls also use up an approval.
func (c *mcpCalls) authorize(ctx context.Context, grant mcpauth.Grant, tool mcpcatalog.Tool, reader *mcpcatalog.Caller, arguments json.RawMessage) ([]string, *refusal) {
	if tool.Scope == "" && tool.ReadOnly() {
		return mcpScopes, nil
	}
	if tool.Scope == "" || c.agents == nil {
		return nil, &refusal{code: "toolset_not_hosted", message: tool.Name + " is not available on the hosted server."}
	}
	if !slices.Contains(grant.WriteToolsets, tool.Toolset) {
		who := "this AI agent"
		if grant.ClientName != "" {
			who = grant.ClientName
		}
		return nil, &refusal{code: "toolset_not_granted", message: fmt.Sprintf("%s needs %q, which the person has not allowed %s yet. "+
			"Ask them to open %s/settings/agents, choose %s and turn it on. Then call again.", tool.Name, tool.Toolset, who, c.consoleOrigin, who)}
	}
	if why := tool.Ask(ctx, reader, arguments); why != "" {
		if len(why) > mcpcatalog.MaxQuestion {
			return nil, &refusal{code: "approval_too_long", message: tool.Name + " needs the person's approval, but the question is too long to show them. Shorten the arguments."}
		}
		if refused := c.approve(ctx, grant, tool, why, arguments); refused != nil {
			return nil, refused
		}
	}
	return append(slices.Clone(mcpScopes), strings.Fields(tool.Scope)...), nil
}

// approve asks for the person's approval of this exact call. The first call creates it and is refused with the
// console link; once the person approved, the same call runs once.
func (c *mcpCalls) approve(ctx context.Context, grant mcpauth.Grant, tool mcpcatalog.Tool, question string, arguments json.RawMessage) *refusal {
	status, id, err := c.agents.Gate(ctx, grant, tool.Name, question, arguments)
	switch {
	case errors.Is(err, mcpauth.ErrTooManyApprovals):
		return &refusal{code: "too_many_approvals", message: "Too many calls are already waiting for the person's approval. Ask them to approve or deny those at " + c.consoleOrigin + "/settings/agents, then call again."}
	case err != nil:
		supportreport.CaptureFromContext(ctx, "paperboat-server", "mcp", "approval", "approval_unavailable", err)
		return &refusal{code: "approval_unavailable", message: "Paperboat could not check the person's approval, so the call did not run. Try again in a moment."}
	}
	switch status {
	case mcpauth.GateApproved:
		return nil
	case mcpauth.GateDenied:
		return &refusal{code: "approval_denied", message: "The person denied this call. Do not repeat it; ask them what they want instead."}
	}
	link := c.consoleOrigin + "/settings/agents/approvals/" + id
	return &refusal{code: "approval_required", link: link, id: id, question: question, message: fmt.Sprintf("%s needs the person's approval, which you cannot give. Ask them to open %s, "+
		"check the call and approve it. Then call %s again with exactly the same arguments; an approval works once.", tool.Name, link, tool.Name)}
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
