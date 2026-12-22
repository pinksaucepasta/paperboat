package httpapi

import (
	"context"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// An agent without a browser (CI, a server) sends an API token to /v1/mcp instead of signing in, as Linear's MCP server
// allows. The token stays exactly what it is on the API: every request a tool makes carries it through apiTokenAuth
// again, so its workspace, scope, expiry and revocation are decided there, per request, and nowhere else.

// mcpTokenCaller is the API token behind a hosted MCP request.
type mcpTokenCaller struct {
	secret     string
	clientName string
}

type mcpTokenKey struct{}

func mcpTokenFrom(ctx context.Context) *mcpTokenCaller {
	caller, _ := ctx.Value(mcpTokenKey{}).(*mcpTokenCaller)
	return caller
}

// mcpTokenRoutes are the routes as an API token reaches them from the network.
func mcpTokenRoutes(opts Options, routes http.Handler) http.Handler {
	limits := opts.Config.RateLimits
	return workspaceQueryContext(apiTokenAuth(opts.APITokens, ratelimit.New(limits.TokenFailuresPerMinute, limits.TokenFailuresBurst, limits.MaxClients), routes))
}

// mcpTokenRefusal stops the calls an API token cannot make here whatever its scope: those that need the person's
// approval, since a token has nobody to ask.
func mcpTokenRefusal(ctx context.Context, tool mcpcatalog.Tool, caller *mcpcatalog.Caller, arguments []byte) *refusal {
	switch {
	case tool.Scope == "" && !tool.ReadOnly():
		return &refusal{code: "toolset_not_hosted", message: tool.Name + " is not available on the hosted server."}
	case tool.Ask(ctx, caller, arguments) != "":
		return &refusal{code: "approval_needs_sign_in", message: tool.Name + " needs the person's approval, and an agent that uses an API token cannot ask for it. Nothing was changed. " +
			"The person can do this in the Paperboat console or with pb, or connect you by signing in instead of with a token."}
	}
	return nil
}

func mcpTokenAbout(token *apitokens.Principal) map[string]any {
	return map[string]any{"signed_in_with": "API token " + token.Name}
}
