package routes

import (
	"errors"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/shared/paging"
)

// Team SSO and directory sync (PLAN F19-02..06). Reads need security.manage or audit.read;
// changes need security.manage.
func registerTeamIdentityRoutes(mux *http.ServeMux, s *teamidentity.Service, read, write func(http.Handler) http.Handler) {
	mux.Handle("GET /v1/teams/{team_id}/identity", read(teamIdentity(s, "status")))
	mux.Handle("POST /v1/teams/{team_id}/identity/portal", write(teamIdentity(s, "portal")))
	mux.Handle("PUT /v1/teams/{team_id}/identity/sso", write(teamIdentity(s, "sso")))
	mux.Handle("PUT /v1/teams/{team_id}/identity/oidc", write(teamIdentity(s, "oidc")))
	mux.Handle("DELETE /v1/teams/{team_id}/identity/oidc", write(teamIdentity(s, "oidc_remove")))
	mux.Handle("POST /v1/teams/{team_id}/identity/domains", write(teamIdentity(s, "domain")))
	mux.Handle("POST /v1/teams/{team_id}/identity/domains/{domain}/verify", write(teamIdentity(s, "domain_verify")))
	mux.Handle("DELETE /v1/teams/{team_id}/identity/domains/{domain}", write(teamIdentity(s, "domain_remove")))
	mux.Handle("PUT /v1/teams/{team_id}/identity/exempt", write(teamIdentity(s, "exempt")))
	mux.Handle("PUT /v1/teams/{team_id}/identity/directory", write(teamIdentity(s, "directory")))
	mux.Handle("POST /v1/teams/{team_id}/identity/setup-link", write(teamIdentity(s, "setup_link")))
	mux.Handle("DELETE /v1/teams/{team_id}/identity/setup-link", write(teamIdentity(s, "setup_link_cancel")))
	mux.Handle("GET /v1/teams/{team_id}/identity/log", read(teamIdentity(s, "log")))
	mux.Handle("PUT /v1/teams/{team_id}/identity/google", write(teamIdentity(s, "google")))
	mux.Handle("POST /v1/teams/{team_id}/identity/google/read", write(teamIdentity(s, "google_read")))
	mux.Handle("DELETE /v1/teams/{team_id}/identity/scim", write(teamIdentity(s, "scim_off")))
	mux.Handle("POST /v1/teams/{team_id}/identity/scim/tokens", write(teamIdentity(s, "scim_token")))
	mux.Handle("DELETE /v1/teams/{team_id}/identity/scim/tokens/{token_id}", write(teamIdentity(s, "scim_token_remove")))
}

func teamIdentity(s *teamidentity.Service, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		serveTeamIdentity(w, r, s, action, account, r.PathValue("team_id"))
	}
}

// serveTeamIdentity does action for account: the member who asks, or who made the setup link that asks (setup_link_handlers.go).
func serveTeamIdentity(w http.ResponseWriter, r *http.Request, s *teamidentity.Service, action, account, team string) {
	limitEnvironmentJSON(w, r, 64<<10)
	var out any
	var err error
	switch action {
	case "status":
		out, err = s.Status(r.Context(), account, team)
	case "log":
		limit, invalid := paging.Limit(r.URL.Query())
		if invalid != nil {
			err = teamidentity.ErrInvalid
			break
		}
		out, err = s.Log(r.Context(), account, team, r.URL.Query().Get("cursor"), limit)
	case "portal":
		var in struct {
			Intent string `json:"intent"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		var link string
		link, err = s.PortalLink(r.Context(), account, team, in.Intent)
		out = map[string]string{"url": link}
	case "sso":
		var in teamidentity.SSOSettings
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.UpdateSSO(r.Context(), account, team, in)
	case "oidc":
		var in teamidentity.OIDCSettings
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.SaveOIDC(r.Context(), account, team, in)
	case "oidc_remove":
		out, err = s.RemoveOIDC(r.Context(), account, team)
	case "domain":
		var in struct {
			Domain string `json:"domain"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.AddDomain(r.Context(), account, team, in.Domain)
	case "domain_verify":
		out, err = s.VerifyDomain(r.Context(), account, team, r.PathValue("domain"))
	case "domain_remove":
		out, err = s.RemoveDomain(r.Context(), account, team, r.PathValue("domain"))
	case "exempt":
		var in struct {
			AccountID string `json:"account_id"`
			Exempt    bool   `json:"exempt"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.SetExempt(r.Context(), account, team, in.AccountID, in.Exempt)
	case "directory":
		var in teamidentity.DirectorySettings
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.UpdateDirectory(r.Context(), account, team, in)
	case "google":
		var in struct {
			Key string `json:"key"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.SaveGoogle(r.Context(), account, team, in.Key)
	case "google_read":
		var in struct {
			Confirm bool `json:"confirm"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.ReadGoogleNow(r.Context(), account, team, in.Confirm)
	case "setup_link":
		var in struct {
			Email string `json:"email"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err = s.CreateSetupLink(r.Context(), account, team, in.Email)
	case "setup_link_cancel":
		out, err = s.CancelSetupLink(r.Context(), account, team)
	case "scim_off":
		out, err = s.StopSCIM(r.Context(), account, team)
	case "scim_token":
		out, err = s.CreateSCIMToken(r.Context(), account, team)
	case "scim_token_remove":
		out, err = s.RemoveSCIMToken(r.Context(), account, team, r.PathValue("token_id"))
	}
	if err == nil {
		writeJSON(w, 200, SuccessResponse{Data: out})
		return
	}
	writeTeamIdentityError(w, r, err)
}

// writeTeamIdentityError answers a failed team identity request: refusals with what to fix, a provider outage as
// retryable.
func writeTeamIdentityError(w http.ResponseWriter, r *http.Request, err error) {
	var review *teamidentity.ReviewRequired
	var provider teamidentity.ErrWorkOS
	var google *teamidentity.GoogleRefused
	switch {
	case errors.As(err, &review):
		writeErrorDetails(w, r, http.StatusConflict, "sso_review_required", review.Error(), map[string]any{"members": review.Members, "access": review.Access, "digest": review.Digest})
	case errors.Is(err, teamidentity.ErrNotFound):
		writeError(w, r, 404, "not_found", "Team is unavailable.")
	case errors.Is(err, teamidentity.ErrForbidden):
		writeError(w, r, 403, "forbidden", teamidentity.ErrForbidden.Error())
	case errors.Is(err, teamidentity.ErrInvalid):
		writeError(w, r, 400, "invalid_request", "Check the SSO or directory setting: session length within the allowed range, a known role and group.")
	case errors.Is(err, teamidentity.ErrNotReady):
		writeError(w, r, 409, "sso_not_ready", teamidentity.ErrNotReady.Error())
	case errors.Is(err, teamidentity.ErrExemptLimit):
		writeError(w, r, 409, "sso_exempt_limit", "This team already has the most SSO-exempt members allowed.")
	case errors.Is(err, teamidentity.ErrSCIMTokens):
		writeError(w, r, 409, "scim_token_limit", "The team has two tokens already. Remove the one your provider no longer uses.")
	case errors.Is(err, teamidentity.ErrSCIMOff):
		writeError(w, r, 404, "scim_off", "This token is gone, or SCIM is off for the team.")
	case errors.Is(err, teamidentity.ErrGoogleOn):
		writeError(w, r, 409, "directory_google_on", "People come from Google. Turn directory sync off first.")
	case errors.Is(err, teamidentity.ErrSCIMOn):
		writeError(w, r, 409, "directory_scim_on", "People come over SCIM. Turn directory sync off first.")
	case errors.Is(err, teamidentity.ErrGoogleKey):
		writeError(w, r, 400, "google_key_invalid", "This is not the key file of a Google service account. Use the whole JSON file.")
	case errors.As(err, &google):
		writeError(w, r, 409, "google_refused", google.Error())
	case errors.Is(err, teamidentity.ErrOrganizationTaken):
		writeError(w, r, 409, "sso_organization_conflict", "This SSO organization is already linked to another team. Contact support and share the reference below.", err)
	case errors.Is(err, teamidentity.ErrNotConfigured):
		writeError(w, r, 503, "sso_unavailable", "SSO is not available on this server.")
	case errors.As(err, &provider) && provider.Rejected():
		// A refusal of the request itself is permanent: say what the provider rejected, never "try again" (P-27).
		message := "The SSO provider refused this request."
		if provider.Reason != "" {
			message = "The SSO provider refused this request: " + strings.TrimRight(provider.Reason, ".") + "."
		}
		message += " Check the team's SSO settings and domain; retrying unchanged will not help."
		details := map[string]any{}
		if provider.Code != "" {
			details["provider_code"] = provider.Code
		}
		writeErrorDetails(w, r, http.StatusUnprocessableEntity, "sso_provider_rejected", message, details, err)
	case errors.As(err, &provider):
		writeError(w, r, 503, "sso_provider_unavailable", "The SSO provider did not answer. Try again in a minute.", err)
	default:
		if refused, ok := companyRefusal(err); ok {
			writeError(w, r, refused.status, refused.code, refused.message)
			return
		}
		// Our own failure (a database error, say), not the provider's: 500, or database_busy when saturated.
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Couldn’t update SSO settings. Try again.", err)
	}
}
