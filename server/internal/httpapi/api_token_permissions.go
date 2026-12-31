package httpapi

import (
	"context"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// tokenAreas are the routes each permission of a limited API token opens (auth.TokenAreas): "read" those under Read,
// "change" both lists. A route in no list is open to such a token only through its scope (scopedTokenRoute), so a new
// route is refused until it is added. What the person may do is still decided by the route itself, on every request.
//
// Not here on purpose: what hands out another credential or widens one that outlives the token (making, changing or
// rotating a recipe, access keys, own-server
// enrollment), and the team's bucket, mail server and log streams, which hold secrets. The console does those.
var tokenAreas = map[string]struct{ Read, Change []string }{
	"machines": {
		Read: []string{
			"GET /v1/machines", "GET /v1/machines/overview", "GET /v1/machines/running-counts", "GET /v1/machines/summary",
			"GET /v1/machines/update-summary", "GET /v1/machines/{machine_id}", "GET /v1/machines/{machine_id}/connection-readiness",
			"GET /v1/machines/{machine_id}/discovered", "GET /v1/machines/{machine_id}/exit-node", "GET /v1/machines/{machine_id}/front-desk",
			"GET /v1/machines/{machine_id}/maintenance-approvals", "GET /v1/machines/{machine_id}/private-access-policy",
			"GET /v1/machines/{machine_id}/ssh-target", "GET /v1/machines/{machine_id}/update-status", "GET /v1/services",
			"GET /v1/services/{service_id}/hosts", "GET /v1/machine-services", "GET /v1/teams/{team_id}/machines",
		},
		Change: []string{
			"PATCH /v1/machines/{machine_id}", "DELETE /v1/machines/{machine_id}", "PUT /v1/machines/{machine_id}/availability-policy",
			"POST /v1/machines/{machine_id}/disconnect", "POST /v1/machines/{machine_id}/discover", "PUT /v1/machines/{machine_id}/exit-node",
			"PUT /v1/machines/{machine_id}/front-desk", "POST /v1/machines/{machine_id}/maintenance-approvals/{approval_id}/approve",
			"POST /v1/machines/{machine_id}/maintenance-approvals/{approval_id}/reject", "PUT /v1/machines/{machine_id}/private-access-policy",
			"PUT /v1/machines/{machine_id}/ssh-target", "POST /v1/services", "PATCH /v1/services/{service_id}", "DELETE /v1/services/{service_id}",
			"POST /v1/services/{service_id}/hosts", "POST /v1/services/{service_id}/wake", "POST /v1/services/{service_id}/check", "POST /v1/teams/{team_id}/machines",
		},
	},
	"tunnels": {
		Read: []string{
			"GET /v1/tunnels", "GET /v1/tunnels/{tunnel_id}", "GET /v1/tunnels/{tunnel_id}/domains", "GET /v1/tunnels/{tunnel_id}/domains/{domain_id}",
			"GET /v1/tunnels/{tunnel_id}/events", "GET /v1/tunnels/{tunnel_id}/ip-rules", "GET /v1/tunnels/{tunnel_id}/routes",
			"GET /v1/tunnels/{tunnel_id}/routes/{route_id}", "GET /v1/tunnels/{tunnel_id}/status",
		},
		Change: []string{
			"PATCH /v1/tunnels/{tunnel_id}", "DELETE /v1/tunnels/{tunnel_id}", "POST /v1/tunnels/{tunnel_id}/domains",
			"DELETE /v1/tunnels/{tunnel_id}/domains/{domain_id}", "PUT /v1/tunnels/{tunnel_id}/ip-rules", "POST /v1/tunnels/{tunnel_id}/pause",
			"POST /v1/tunnels/{tunnel_id}/make-permanent",
			"POST /v1/tunnels/{tunnel_id}/resume", "POST /v1/tunnels/{tunnel_id}/routes", "PATCH /v1/tunnels/{tunnel_id}/routes/{route_id}",
			"DELETE /v1/tunnels/{tunnel_id}/routes/{route_id}",
		},
	},
	"recipes": {
		Read:   []string{"GET /v1/workspaces/{ws}/recipes", "GET /v1/workspaces/{ws}/recipes/{name}"},
		Change: []string{"POST /v1/workspaces/{ws}/recipes/{name}/revoke"},
	},
	"config_sync": {
		Read: []string{
			"GET /v1/config-sync/status", "GET /v1/machines/{machine_id}/config-assignment", "GET /v1/machines/{machine_id}/config-assignment/warning",
			"GET /v1/machines/{machine_id}/config-rule",
		},
		Change: []string{
			"PUT /v1/machines/{machine_id}/config-assignment", "DELETE /v1/machines/{machine_id}/config-assignment",
			"POST /v1/machines/{machine_id}/config-assignment/approve", "POST /v1/machines/{machine_id}/config-assignment/consent",
			"DELETE /v1/machines/{machine_id}/config-assignment/consent",
		},
	},
	"env": {
		Read: []string{
			"GET /v1/environment-vault", "GET /v1/environment/scopes", "GET /v1/environment/scopes/{kind}/{owner_id}",
			"GET /v1/environment/scopes/{owner_kind}/{owner_id}/records", "GET /v1/environment/scopes/{owner_kind}/{owner_id}/records/{record_id}",
			"GET /v1/environment/records", "GET /v1/environment/layers", "GET /v1/environment/layers/{machine_id}",
			"GET /v1/environment/layers/{machine_id}/records", "GET /v1/environment/grants", "GET /v1/environment/teams/{team_id}",
			"GET /v1/workspaces/{ws}/env-vaults", "GET /v1/workspaces/{ws}/env-vaults/{name}",
		},
		Change: []string{
			"PUT /v1/environment/scopes/{kind}/{owner_id}", "PUT /v1/environment/scopes/{owner_kind}/{owner_id}/records",
			"PUT /v1/environment/layers/{machine_id}", "POST /v1/workspaces/{ws}/env-vaults", "DELETE /v1/workspaces/{ws}/env-vaults/{name}",
			"PUT /v1/workspaces/{ws}/env-vaults/{name}/values",
		},
	},
	"access_policy": {
		Read: []string{
			"GET /v1/workspaces/{ws}/policy", "GET /v1/workspaces/{ws}/policy/versions", "POST /v1/workspaces/{ws}/policy/validate",
			"POST /v1/workspaces/{ws}/policy/explain", "GET /v1/workspaces/{ws}/tags", "GET /v1/teams/{team_id}/grants",
			"GET /v1/teams/{team_id}/machine-access", "GET /v1/teams/{team_id}/machine-access/{machine_id}",
		},
		Change: []string{
			"PUT /v1/workspaces/{ws}/policy", "POST /v1/workspaces/{ws}/policy/restore", "PUT /v1/workspaces/{ws}/machines/{machine}/tags",
			"POST /v1/teams/{team_id}/grants", "POST /v1/teams/{team_id}/machine-grants", "POST /v1/teams/{team_id}/machine-access",
		},
	},
	"members": {
		Read: []string{"GET /v1/teams/{team_id}", "GET /v1/teams/{team_id}/members", "GET /v1/teams/{team_id}/invitations", "GET /v1/team-roles"},
		Change: []string{
			"POST /v1/teams/{team_id}/invitations", "POST /v1/teams/{team_id}/invitations/check", "POST /v1/teams/{team_id}/invitations/{invitation_id}/cancel",
			"POST /v1/teams/{team_id}/invitations/{invitation_id}/resend", "POST /v1/teams/{team_id}/actions",
		},
	},
	"logs": {
		Read: []string{"GET /v1/activity", "GET /v1/activity/export", "GET /v1/flows", "GET /v1/flows/export", "GET /v1/usage"},
	},
	"regions_domains": {
		Read:   []string{"GET /v1/edges", "GET /v1/edges/pair", "GET /v1/regions/own", "GET /v1/relays", "GET /v1/domains", "GET /v1/domains/{domain_id}"},
		Change: []string{"PUT /v1/edges/pair", "POST /v1/edges/pair/preview", "POST /v1/domains", "DELETE /v1/domains/{domain_id}", "POST /v1/domains/{domain_id}/check"},
	},
}

// tokenNever are the routes no API token opens, whatever it may do: buying, the team's sign-in settings, making a team,
// giving a team a config repository.
// Making tokens, and deleting, leaving or giving away a team are refused by their own handlers.
var tokenNever = []string{
	"POST /v1/billing/", "PUT /v1/billing/", "PATCH /v1/billing/", "DELETE /v1/billing/",
	"POST /v1/teams/{team_id}/identity/", "PUT /v1/teams/{team_id}/identity/", "DELETE /v1/teams/{team_id}/identity/",
	"POST /v1/teams", "POST /v1/teams/{team_id}/config-repositories/git",
}

// accountRoutes are the routes about the person, in no team: what they own, who they signed in, what they are invited to.
// A team's API token is refused them as those of another workspace (pathWorkspace).
var accountRoutes = []string{
	"GET /v1/machines/overview",
	"PUT /v1/environment-vault", "POST /v1/environment-vault/reset", "GET /v1/environment/users/{account_id}/sharing",
	"POST /v1/environment/rotate-personal", "PUT /v1/environment/rotate-personal/{operation_id}/scopes", "DELETE /v1/environment/rotate-personal/{operation_id}",
	"GET /v1/auth/cli-client-sessions", "DELETE /v1/auth/cli-client-sessions/{cli_client_session_id}", "POST /v1/auth/cli-client-sessions/revoke-others",
	"GET /v1/config-repositories/candidates", "POST /v1/config-repositories", "DELETE /v1/config-repositories/{repository_id}", "GET /v1/config-sync/team-requests",
	"GET /v1/github/status", "GET /v1/github/repositories", "POST /v1/github/native-links", "GET /v1/github/native-links/{link_id}", "DELETE /v1/github/native-links/{link_id}",
	"GET /v1/team-invitations/{invitation_id}", "POST /v1/team-invitations/{invitation_id}/accept", "POST /v1/team-invitations/{invitation_id}/decline",
	"GET /v1/team-inbox/policy", "PUT /v1/team-inbox/policy", "GET /v1/mcp-clients", "DELETE /v1/mcp-clients/{id}",
	"GET /v1/announcements", "POST /v1/announcements/read", "POST /v1/announcements/{announcement_id}/dismiss",
}

// tokenRule is what tokenRules says about a route.
type tokenRule struct {
	never  bool
	area   string
	change bool
}

func (tokenRule) ServeHTTP(http.ResponseWriter, *http.Request) {}

// tokenRules matches a request the way the router does, so an encoded or odd path cannot be read one way here and
// another way there.
var tokenRules = func() *http.ServeMux {
	mux := http.NewServeMux()
	for area, routes := range tokenAreas {
		for _, pattern := range routes.Read {
			mux.Handle(pattern, tokenRule{area: area})
		}
		for _, pattern := range routes.Change {
			mux.Handle(pattern, tokenRule{area: area, change: true})
		}
	}
	for _, pattern := range tokenNever {
		mux.Handle(pattern, tokenRule{never: true})
	}
	return mux
}()

// tokenGrant is how a request made with an API token came to be allowed. narrowed: the token's scope opened the route, so
// lists and ids are held to the scope too. area: a permission opened it, for all of the workspace. Neither: a full token.
type tokenGrant struct {
	narrowed bool
	area     string
}

type tokenGrantKey struct{}

// tokenMayCall holds a request made with an API token, or a pb session made from one, to what the token may do, and
// answers a refused one itself.
func tokenMayCall(w http.ResponseWriter, r *http.Request, limited bool, permissions auth.TokenPermissions) (tokenGrant, bool) {
	handler, _ := tokenRules.Handler(r)
	rule, _ := handler.(tokenRule)
	switch {
	case rule.never:
		writeTokenNever(w, r)
	case !limited:
		return tokenGrant{}, true
	case rule.area != "" && permissions.Allow(rule.area, rule.change):
		return tokenGrant{area: rule.area}, true
	case scopedTokenRoute(r):
		return tokenGrant{narrowed: true}, true
	default:
		writeOutsideTokenScope(w, r)
	}
	return tokenGrant{}, false
}

func writeTokenNever(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusForbidden, "browser_session_required", "Use the console for this; API tokens cannot do it.")
}

// tokenTeamAction holds a team action to the request's API token: no token deletes, leaves or gives away a team, and
// the members permission covers its members only, not the team's settings or its policy.
func tokenTeamAction(w http.ResponseWriter, r *http.Request, action string) bool {
	if !withAPIToken(r) {
		return true
	}
	if action == "delete" || action == "transfer" || action == "leave" {
		writeTokenNever(w, r)
		return false
	}
	if grant, _ := r.Context().Value(tokenGrantKey{}).(tokenGrant); grant.area != "" && action != "role" && action != "remove" {
		writeOutsideTokenScope(w, r)
		return false
	}
	return true
}

// clientMayCall is tokenMayCall for a pb session, which from here on is narrowed only where the scope opened the route.
func clientMayCall(w http.ResponseWriter, r *http.Request, client *auth.ClientPrincipal) (*http.Request, bool) {
	if client.APITokenID == "" {
		return r, true
	}
	grant, ok := tokenMayCall(w, r, client.APITokenScoped, client.APITokenPermissions)
	client.APITokenScoped = grant.narrowed
	return r.WithContext(context.WithValue(r.Context(), tokenGrantKey{}, grant)), ok
}
