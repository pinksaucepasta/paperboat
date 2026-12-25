package httpapi

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// viewerPolicyAuth admits a browser session, or a pb sign-in that holds the access scope of the policy's resource
// kind (tunnels:read, tunnels:write).
func viewerPolicyAuth(users *auth.Service, machines *auth.DeviceService, access string, next http.Handler) http.Handler {
	scoped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("resource_kind") != "tunnel" {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "The viewer policy is not valid.")
			return
		}
		requireScope("tunnels:"+access, next).ServeHTTP(w, r)
	})
	if machines == nil {
		return requireAuth(users, scoped)
	}
	return requireAnyAuth(users, machines, scoped)
}

// viewerPolicyActor is the signed-in account of a browser session or a pb sign-in. An API token, a pb session made from one
// and a recipe's session are not a person: they neither read who may open a tunnel nor let anyone in. They close it by its
// access_mode. It writes the refusal.
func viewerPolicyActor(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, ok := principalFromContext(r.Context())
	if ok && (withAPIToken(r) || p.Client != nil && (p.Client.APITokenID != "" || p.Client.RecipeID != "")) {
		writeError(w, r, http.StatusForbidden, "viewer_policy_needs_person", "Only a signed-in person can see or change the people who can open a tunnel. Do it on the tunnel's page in the console, or with pb signed in as yourself.")
		return "", false
	}
	if !ok || p.User.ID == "" || p.Client == nil && p.Session.ID == "" {
		writeError(w, r, http.StatusUnauthorized, "authentication_required", "Sign in to see or change this access policy.")
		return "", false
	}
	return p.User.ID, true
}

// viewerPolicies is what saves viewer policies, or nil on a server without browser access.
func viewerPolicies(h *BrowserAccessHandlers) viewerPolicySetter {
	if h == nil || h.Access == nil {
		return nil
	}
	return h.Access
}

func browserViewerPolicyError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case err == browseraccess.ErrInvalid:
		writeError(w, r, http.StatusBadRequest, "invalid_request", "The viewer policy is not valid.")
	case err == browseraccess.ErrPolicyConflict:
		writeError(w, r, http.StatusConflict, "viewer_policy_conflict", "The viewer policy changed. Reload it and apply the change again.")
	case err == browseraccess.ErrPolicyOwnerChanged:
		writeError(w, r, http.StatusConflict, "viewer_policy_owner_changed", "The resource owner changed since this policy was configured. Reload the policy before changing it.")
	case err == browseraccess.ErrPolicyWidening:
		writeError(w, r, http.StatusConflict, "native_access_widening_denied", "This access cannot be set: a private tunnel can be limited to its owner or to listed email addresses and domains, and a team one to its owner.")
	case err == browseraccess.ErrPlanBrowserPublic:
		details := map[string]any{"plan": "free"}
		if billing := planlimits.BillingURL(); billing != "" {
			details["billing_url"] = billing
		}
		writeErrorDetails(w, r, http.StatusConflict, "browser_public_needs_pro", BrowserPublicNeedsPro, details)
	case err == browseraccess.ErrNotAuthorized:
		writeError(w, r, http.StatusNotFound, "not_found", "Resource not found.")
	case errors.Is(err, teams.ErrSSORequired):
		writeWorkspaceError(w, r, workspace.ErrSSORequired)
	default:
		writeError(w, r, http.StatusServiceUnavailable, "viewer_policy_unavailable", "Viewer policy could not be loaded or saved. Retry after the service recovers.", err)
	}
}

func (h *BrowserAccessHandlers) ViewerPolicyGet(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	actor, ok := viewerPolicyActor(w, r)
	if !ok {
		return
	}
	policy, err := h.Access.GetViewerPolicy(r.Context(), actor, r.PathValue("resource_kind"), r.PathValue("resource_id"))
	if err != nil {
		browserViewerPolicyError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, SuccessResponse{Data: policy})
}

func (h *BrowserAccessHandlers) ViewerPolicyPut(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	actor, ok := viewerPolicyActor(w, r)
	if !ok {
		return
	}
	raw, err := browserBody(w, r)
	if err != nil {
		browserViewerPolicyError(w, r, err)
		return
	}
	var body struct {
		Audience           string   `json:"audience"`
		TeamID             string   `json:"team_id,omitempty"`
		AllowedEmails      []string `json:"allowed_emails,omitempty"`
		EmailDomain        string   `json:"email_domain,omitempty"`
		ExpectedGeneration int64    `json:"expected_generation"`
	}
	if err = browserDecode(raw, &body); err != nil {
		browserViewerPolicyError(w, r, err)
		return
	}
	policy, err := h.Access.SetViewerPolicy(r.Context(), browseraccess.SetViewerPolicyRequest{
		ActorAccountID: actor, ResourceKind: r.PathValue("resource_kind"),
		ResourceID: r.PathValue("resource_id"),
		Audience:   body.Audience, TeamID: body.TeamID, AllowedEmails: body.AllowedEmails,
		EmailDomain: body.EmailDomain, ExpectedGeneration: body.ExpectedGeneration,
	})
	if err != nil {
		browserViewerPolicyError(w, r, err)
		return
	}
	if policy.ServingState != "ready" {
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusAccepted, SuccessResponse{Data: policy})
		return
	}
	writeJSON(w, http.StatusOK, SuccessResponse{Data: policy})
}
