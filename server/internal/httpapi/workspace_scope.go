package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type workspaceQuerySelection struct {
	present bool
	scope   workspace.Scope
	err     error
}

type workspaceQueryKey struct{}

// workspaceQueryContext parses the optional selector before routing, then
// leaves account and membership validation to the authenticated handler.
func workspaceQueryContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values, present := r.URL.Query()["workspace"]
		selection := workspaceQuerySelection{present: present}
		if present {
			if len(values) != 1 {
				selection.err = workspace.ErrInvalid
			} else {
				selection.scope, selection.err = workspace.Parse(values[0])
			}
		}
		ctx := contextWithWorkspaceQuery(r, selection)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func contextWithWorkspaceQuery(r *http.Request, selection workspaceQuerySelection) context.Context {
	ctx := context.WithValue(r.Context(), workspaceQueryKey{}, selection)
	if selection.present && selection.err == nil {
		ctx = workspace.WithContext(ctx, selection.scope)
	}
	return ctx
}

// BindWorkspaceSelector combines the router's optional query selector with a
// selector inside a signed JSON body. When requireBody is true, a query
// selector must also appear in the signed body; an absent query and body keeps
// the existing resource-bound behavior. Returned requests carry the parsed
// scope in context for downstream services.
func BindWorkspaceSelector(r *http.Request, bodyWorkspace *string, requireBody bool) (*http.Request, workspace.Scope, bool, error) {
	selection, ok := r.Context().Value(workspaceQueryKey{}).(workspaceQuerySelection)
	if !ok {
		values, present := r.URL.Query()["workspace"]
		selection = workspaceQuerySelection{present: present}
		if present {
			if len(values) != 1 {
				selection.err = workspace.ErrInvalid
			} else {
				selection.scope, selection.err = workspace.Parse(values[0])
			}
		}
	}
	if selection.err != nil {
		return r, workspace.Scope{}, false, selection.err
	}
	if requireBody && selection.present && bodyWorkspace == nil {
		return r, workspace.Scope{}, false, workspace.ErrInvalid
	}
	if bodyWorkspace == nil {
		if !selection.present {
			return r, workspace.Scope{}, false, nil
		}
		return r.WithContext(workspace.WithContext(r.Context(), selection.scope)), selection.scope, true, nil
	}
	bodyScope, err := workspace.Parse(*bodyWorkspace)
	if err != nil {
		return r, workspace.Scope{}, false, err
	}
	if selection.present && selection.scope != bodyScope {
		return r, workspace.Scope{}, false, workspace.ErrInvalid
	}
	return r.WithContext(workspace.WithContext(r.Context(), bodyScope)), bodyScope, true, nil
}

func requestWorkspace(r *http.Request) (workspace.Scope, bool, error) {
	_, scope, present, err := BindWorkspaceSelector(r, nil, false)
	return scope, present, err
}

// selectedWorkspace is the workspace a list is about: the selector's, else the one the request is pinned to, else Personal.
func selectedWorkspace(r *http.Request) (workspace.Scope, error) {
	scope, present, err := requestWorkspace(r)
	if present || err != nil {
		return scope, err
	}
	if pin, pinned := pinnedWorkspace(r.Context()); pinned {
		return pin, nil
	}
	return workspace.Scope{ID: "personal"}, nil
}

// requireWorkspaceTarget prevents a selected workspace from being used to
// manage an explicitly targeted resource owned by another workspace. Requests
// without a selector keep their existing resource-bound behavior.
func requireWorkspaceTarget(w http.ResponseWriter, r *http.Request, target workspace.Scope) bool {
	selected, present, err := requestWorkspace(r)
	if err != nil {
		writeWorkspaceError(w, r, err)
		return false
	}
	if present && selected != target {
		writeError(w, r, http.StatusConflict, "workspace_target_conflict", "The requested resource does not belong to the selected workspace.")
		return false
	}
	return true
}

func requirePersonalWorkspaceTarget(w http.ResponseWriter, r *http.Request) bool {
	return requireWorkspaceTarget(w, r, workspace.Scope{ID: "personal"})
}

func requireTeamWorkspaceTarget(w http.ResponseWriter, r *http.Request, teamID string) bool {
	if pin, pinned := pinnedWorkspace(r.Context()); pinned && pin.TeamID != teamID {
		writeOtherWorkspace(w, r, pin)
		return false
	}
	return requireWorkspaceTarget(w, r, workspace.Scope{ID: teamID, TeamID: teamID})
}

// pinnedWorkspace is the only workspace a request may act in: that of its API token, used directly or through a pb
// session made from it, or that of the recipe its session was paired from.
func pinnedWorkspace(ctx context.Context) (workspace.Scope, bool) {
	p, _ := principalFromContext(ctx)
	switch {
	case p.APIToken != nil:
		return p.APIToken.Workspace, true
	case p.Client != nil && p.Client.APITokenID != "":
		return teamOrPersonal(p.Client.APITokenTeamID), true
	case p.Client != nil && p.Client.RecipeID != "":
		return teamOrPersonal(p.Client.RecipeTeamID), true
	}
	return workspace.Scope{}, false
}

// pathWorkspace is the workspace the route's path names, or "". TestEveryWorkspaceInAPathIsHeldToThePin fails for a
// route that names one differently.
func pathWorkspace(r *http.Request) string {
	if id := r.PathValue("ws") + r.PathValue("team_id"); id != "" { // no route has both
		return id
	}
	if r.PathValue("owner_kind") == "team" || r.PathValue("kind") == "team" {
		return r.PathValue("owner_id")
	}
	if strings.HasPrefix(r.URL.Path, "/v1/billing/workspaces/personal") {
		return "personal"
	}
	return ""
}

// holdToPinnedWorkspace refuses a pinned request that names another workspace in its selector or path. The
// authentication wrappers call it for every route, inside the mux, where the path values are known.
func holdToPinnedWorkspace(w http.ResponseWriter, r *http.Request) bool {
	pin, pinned := pinnedWorkspace(r.Context())
	if !pinned {
		return true
	}
	selection, _ := r.Context().Value(workspaceQueryKey{}).(workspaceQuerySelection)
	named := pathWorkspace(r)
	if selection.present && selection.err == nil && selection.scope != pin || named != "" && named != pin.ID {
		writeOtherWorkspace(w, r, pin)
		return false
	}
	return true
}

func writeOtherWorkspace(w http.ResponseWriter, r *http.Request, pin workspace.Scope) {
	writeError(w, r, http.StatusForbidden, "workspace_unavailable", "This API token or recipe works only in the workspace "+pin.ID+".")
}

func personalWorkspaceContext(ctx context.Context) context.Context {
	if _, selected := workspace.FromContext(ctx); selected {
		return ctx
	}
	return workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
}

// ValidateWorkspaceSelection verifies a parsed request scope after the caller
// has established the account or signed machine principal. It is shared by
// ordinary user routes and signed publisher handlers.
func ValidateWorkspaceSelection(ctx context.Context, service *workspace.Service, account string) (workspace.Scope, bool, error) {
	scope, present, err := validateWorkspaceSelection(ctx, service, account)
	// A token's request always has its workspace selected (apiTokenAuth, clientContext); a recipe's session names it.
	if pin, pinned := pinnedWorkspace(ctx); pinned && err == nil && scope != pin && (present || pin.TeamID != "") {
		return workspace.Scope{}, false, workspace.ErrForbidden
	}
	return scope, present, err
}

func validateWorkspaceSelection(ctx context.Context, service *workspace.Service, account string) (workspace.Scope, bool, error) {
	if selection, ok := ctx.Value(workspaceQueryKey{}).(workspaceQuerySelection); ok {
		if selection.err != nil {
			return workspace.Scope{}, false, workspace.ErrInvalid
		}
		if selection.present {
			if service == nil {
				return workspace.Scope{}, false, workspace.ErrForbidden
			}
			if err := service.Validate(ctx, account, selection.scope); err != nil {
				return workspace.Scope{}, false, err
			}
			return selection.scope, true, nil
		}
	}
	scope, present := workspace.FromContext(ctx)
	if !present {
		return workspace.Scope{}, false, nil
	}
	if service == nil {
		return workspace.Scope{}, false, workspace.ErrForbidden
	}
	if err := service.Validate(ctx, account, scope); err != nil {
		return workspace.Scope{}, false, err
	}
	return scope, true, nil
}

func requireWorkspaceSelection(service *workspace.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if _, _, err := ValidateWorkspaceSelection(r.Context(), service, p.User.ID); err != nil {
			writeWorkspaceError(w, r, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeWorkspaceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case expectedHTTPErrorOnly(err, workspace.ErrSSORequired):
		writeError(w, r, http.StatusForbidden, "team_sso_required", "This team requires signing in through your company's SSO. Sign in again (pb login, or sign out and in on the console) with your work email.")
	case expectedHTTPErrorOnly(err, workspace.ErrInvalid):
		writeError(w, r, http.StatusBadRequest, "invalid_workspace", "Choose Personal or one canonical team workspace.")
	case expectedHTTPErrorOnly(err, workspace.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "workspace_unavailable", "This workspace is unavailable to the current account.")
	default:
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Workspace authority could not be verified.", err)
	}
}
