package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// pathParametersOfNoWorkspace are the path parameters that name something other than a workspace. An API token may use
// them for whatever its creator may reach in the token's workspace; the owning service decides that.
var pathParametersOfNoWorkspace = []string{"account_id", "announcement_id", "app_id", "approval_id", "capability", "cli_client_session_id",
	"conflict_revision", "credential_id", "delivery_id", "document_id", "domain_id", "endpoint_id", "enrollment_id", "environment_id", "file_id",
	"generation", "helper_id", "id", "installationID", "joinID", "serverID", "intent_id", "invitation_id", "key_id", "kind", "link_id", "machine", "machine_id", "name", "operation",
	"operation_id", "owner_kind", "policy_id", "provider_id", "record_id", "recording_id", "reference", "regionID", "repository_id", "request_id",
	"resourceID", "resourceKind", "resource_id", "resource_kind", "route_id", "service_id", "session_id", "set_id", "share_id", "tunnelID", "tunnel_id", "user_code"}

// workspacePaths are the routes of the router's source whose path names a workspace, as "METHOD /path".
func workspacePaths(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, line := range routerSource(t) {
		m := routePathPattern.FindStringSubmatch(line.text)
		// The areas of an API token (api_token_permissions.go) name whole groups of routes by a prefix, not a route.
		// The routes of server/ee are not on this test's router: TestEveryWorkspaceInAPathIsHeldToThePin there.
		if m == nil || strings.HasPrefix(m[2], "/v1/admin/") || strings.HasPrefix(line.file, "../../ee/") ||
			strings.HasSuffix(m[2], "/") && strings.HasSuffix(line.file, "api_token_permissions.go") {
			continue
		}
		names := false
		for _, p := range pathParameter.FindAllStringSubmatch(m[2], -1) {
			names = names || !slices.Contains(pathParametersOfNoWorkspace, p[1])
		}
		if names && m[1] == "" {
			t.Errorf("%s: %s is registered without its method on the same line; write it out so this test sees it", line.file, m[2])
		}
		if route := m[1] + " " + m[2]; names && !slices.Contains(out, route) {
			out = append(out, route)
		}
	}
	return out
}

// An API token acts only in its own workspace, whatever its creator owns: every route whose path names a workspace
// refuses a token of another one before its handler runs. A new route is found in the router's source; one whose
// parameter is not known fails until pathWorkspace reads it (or the list above says it names no workspace).
func TestEveryWorkspaceInAPathIsHeldToThePin(t *testing.T) {
	router := NewRouter(Options{
		Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: &auth.Service{}, DeviceAuth: &auth.DeviceService{},
		Workspaces: workspace.New(nil, ""), Teams: struct {
			teamAPI
			teamInvitationAPI
		}{}, TeamInbox: &teaminbox.Service{}, Policy: struct{ policyAPI }{}, APITokens: &apitokens.Service{}, Recipes: &recipes.Service{},
		Recordings: &recordings.Service{}, TeamBuckets: &teambucket.Service{},
		ConfigAssignments: &controlplane.ConfigAssignmentService{}, EnvironmentVariables: &environment.Service{}, MCPAgents: &mcpauth.Authorizer{},
		MCPVerifier: struct{ MCPTokenVerifier }{}, MCPAuthorizer: struct{ MCPAuthorizer }{},
	})
	answer := func(route, id string, pin workspace.Scope) (out string) {
		defer func() {
			if recover() != nil { // the test's empty services: past every check
				out = "reached the handler"
			}
		}()
		method, path, _ := strings.Cut(route, " ")
		path = pathParameter.ReplaceAllStringFunc(path, func(p string) string {
			switch name := strings.Trim(p, "{}"); {
			case name == "kind" && strings.Contains(route, "{owner_id}"), name == "owner_kind":
				return "team"
			case slices.Contains(pathParametersOfNoWorkspace, name):
				return "x_1"
			}
			return id
		})
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		token := principal{User: auth.User{ID: "user_1"}, APIToken: &apitokens.Principal{TokenID: "token_1", Workspace: pin}}
		ctx = workspace.WithPin(workspace.WithContext(context.WithValue(ctx, authContextKey{}, token), pin), pin) // as apiTokenAuth
		request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader("{}"))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var body ErrorResponse
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		if recorder.Code == http.StatusNotFound && body.Error.Code == serverfeature.MissingCode {
			return "not registered"
		}
		return body.Error.Code
	}
	own := workspace.Scope{ID: "own-team", TeamID: "own-team"}
	routes := workspacePaths(t)
	if len(routes) < 50 {
		t.Fatalf("%d routes name a workspace; the router registers its routes in a way this test no longer reads", len(routes))
	}
	for _, route := range routes {
		switch got := answer(route, "other-team", own); got {
		case "workspace_unavailable", "browser_session_required":
		case "not registered":
			t.Errorf("%s: give this test's router the service that registers it", route)
		default:
			t.Errorf("%s with a token of another workspace = %q, want workspace_unavailable: pathWorkspace must read the id", route, got)
		}
	}
	for _, route := range []string{"GET /v1/workspaces/{ws}/policy"} {
		if got := answer(route, "personal", own); got != "workspace_unavailable" && got != "browser_session_required" {
			t.Errorf("%s with a team's token = %q", route, got)
		}
	}
}

// A list asked for without a selector is about the workspace the request is pinned to, never the creator's Personal one.
func TestAPinnedRequestWithoutASelectorIsAboutItsWorkspace(t *testing.T) {
	team, personal := workspace.Scope{ID: "own-team", TeamID: "own-team"}, workspace.Scope{ID: "personal"}
	for name, c := range map[string]struct {
		ctx  context.Context
		want workspace.Scope
	}{
		"token":                     {workspace.WithPin(t.Context(), team), team},
		"session made from a token": {clientContext(t.Context(), auth.ClientPrincipal{APITokenID: "token_1", APITokenTeamID: team.ID}), team},
		"recipe session":            {clientContext(t.Context(), auth.ClientPrincipal{RecipeID: "recipe_1", RecipeTeamID: team.ID}), team},
		"personal token's session":  {clientContext(t.Context(), auth.ClientPrincipal{APITokenID: "token_1"}), personal},
		"pb login":                  {clientContext(t.Context(), auth.ClientPrincipal{SessionID: "session_1"}), personal},
		"console":                   {t.Context(), personal},
	} {
		request := httptest.NewRequestWithContext(c.ctx, http.MethodGet, "/v1/activity", nil)
		if got, err := selectedWorkspace(request); err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, c.want)
		}
		wantServers := selfhost.Scope{Kind: "account", ID: "user_1"}
		if c.want.TeamID != "" {
			wantServers = selfhost.Scope{Kind: "team", ID: c.want.TeamID}
		}
		if got := edgePairScope(request, "user_1"); got != wantServers {
			t.Errorf("%s: regions of %v, want %v", name, got, wantServers)
		}
	}
}

// A route that is renamed cannot leave the list of what a team's token is refused.
func TestAccountRoutesAreRegistered(t *testing.T) {
	registered := registeredRoutes(routerSource(t))
	for _, route := range accountRoutes {
		if !slices.Contains(registered, route) {
			t.Errorf("no route is registered as %q", route)
		}
	}
}
