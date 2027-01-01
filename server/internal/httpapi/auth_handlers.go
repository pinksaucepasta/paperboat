package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/accountprefs"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type authContextKey struct{}

type principal struct {
	User    auth.User
	Session auth.Session
	Client  *auth.ClientPrincipal
	// APIToken is set when an API token authenticated the request (see apiTokenAuth).
	APIToken *apitokens.Principal
	// MCP is set on the requests a hosted MCP tool call replays in-process (mcpReplay). No network request can carry
	// it: the MCP endpoint's own token is accepted on /v1/mcp alone.
	MCP bool
	// MCPGrant is what the person allowed the hosted MCP authorization behind this request (set with MCP).
	MCPGrant *mcpauth.Grant
}

// origin is what a credential made by this request comes from; unknown for a hosted agent, which makes none.
func (p principal) origin() auth.Origin {
	switch {
	case p.MCP:
		return auth.Origin{}
	case p.APIToken != nil:
		return auth.ByAPIToken(p.APIToken.TokenID)
	case p.Client != nil && p.Client.APITokenID != "":
		return auth.ByAPIToken(p.Client.APITokenID)
	case p.Client != nil && p.Client.RecipeID != "":
		return auth.ByRecipe(p.Client.RecipeID)
	case p.Client != nil && p.Client.SessionID != "" || p.Session.ID != "":
		return auth.ByPerson()
	}
	return auth.Origin{}
}

func SignInState(service *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state, err := service.NewOAuthState()
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		service.SetOAuthStateCookie(w, state)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"state": state}})
	}
}

func SignInCallback(service *auth.Service) http.HandlerFunc {
	type request struct {
		Code        string `json:"code"`
		RedirectURI string `json:"redirect_uri"`
		State       string `json:"state"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if err := service.ValidateBrowserRequest(r); err != nil {
			writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
			return
		}
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		if err := service.ValidateOAuthState(r, body.State); err != nil {
			writeError(w, r, http.StatusForbidden, "oauth_state_failed", "This sign-in expired or didn’t start in this browser. Start signing in again.")
			return
		}
		var open string // a broken or ended session is none
		if _, session, err := service.AuthenticateRequest(r.Context(), r); err == nil {
			open = session.ID
		}
		user, session, err := service.VerifyCallback(r.Context(), auth.CallbackInput{
			Session:     open,
			Code:        body.Code,
			RedirectURI: body.RedirectURI,
			State:       body.State,
		})
		if err != nil {
			writeSignInFailure(w, r, err)
			return
		}
		service.ClearOAuthStateCookie(w)
		service.SetSessionCookies(w, session)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: mePayload(user)})
	}
}

func writeSignInFailure(w http.ResponseWriter, r *http.Request, err error) {
	if writeEmailPolicyError(w, r, err) {
		return
	}
	if errors.Is(err, auth.ErrAccountBanned) {
		writeError(w, r, http.StatusForbidden, "account_banned", "This account cannot sign in. Contact support and quote the reference.", err)
		return
	}
	if errors.Is(err, auth.ErrIPBlocked) {
		writeError(w, r, http.StatusForbidden, "ip_blocked", "Sign-in from this network is blocked. Contact support and quote the reference.", err)
		return
	}
	if errors.Is(err, auth.ErrCompanyAccountFirst) {
		logHTTPRejection(r, http.StatusConflict, "company_account_first", err)
		writeError(w, r, http.StatusConflict, "company_account_first", "You already have a Paperboat account. Sign in to it first, then to your company.")
		return
	}
	var verification *auth.SignInError
	if errors.As(err, &verification) && verification.Reason == "email_not_verified" {
		logHTTPRejection(r, http.StatusForbidden, "email_not_verified", err)
		writeError(w, r, http.StatusForbidden, "email_not_verified", "Verify your email address, then sign in again.")
		return
	}
	if errors.Is(err, auth.ErrImpersonation) || errors.As(err, &verification) && verification.HTTPStatus == http.StatusBadRequest {
		logHTTPRejection(r, http.StatusUnauthorized, "auth_callback_failed", err)
		writeError(w, r, http.StatusUnauthorized, "auth_callback_failed", "Authentication callback could not be verified.", err)
		return
	}
	if errors.As(err, &verification) {
		writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "The sign-in provider is unavailable right now. Try again in a moment.", err)
		return
	}
	writeError(w, r, http.StatusInternalServerError, "auth_callback_failed", "Authentication callback could not be completed.", err)
}

func logout(service *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := service.ValidateBrowserRequest(r); err != nil {
			writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
			return
		}
		if unsafeMethod(r.Method) {
			if err := service.ValidateCSRF(r.Context(), r); err != nil {
				writeCSRFValidationError(w, r, err)
				return
			}
		}
		logoutURL, err := service.Logout(r.Context(), r)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		service.ClearSessionCookies(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"status": "logged_out", "logout_url": logoutURL}})
	}
}

func csrf(service *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := service.CSRFToken(r)
		if !ok {
			p, principalOK := principalFromContext(r.Context())
			if !principalOK {
				writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
				return
			}
			refreshed, err := service.RefreshCSRF(r.Context(), p.Session)
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
				return
			}
			service.SetCSRFCookie(w, refreshed, p.Session.ExpiresAt)
			token = refreshed
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"csrf_token": token}})
	}
}

// mayCreateTeam is nil where the account is not this server's own; anybody makes a team there, and the answer leaves the field out.
func me(preferences *accountprefs.Service, mayCreateTeam func(context.Context, string) (bool, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		payload := mePayload(p.User)
		payload["hide_email"] = false
		if preferences != nil {
			// In the same answer as the address, so that no page shows it first.
			prefs, err := preferences.Get(r.Context(), p.User.ID)
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "preferences_unavailable", "Your preferences could not be read. Retry.", err)
				return
			}
			payload["hide_email"] = prefs.HideEmail
		}
		if mayCreateTeam != nil {
			may, err := mayCreateTeam(r.Context(), p.User.ID)
			if err != nil {
				writeSignInError(w, r, err)
				return
			}
			payload["may_create_team"] = may
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: payload})
	}
}

func mePayload(user auth.User) map[string]any {
	return map[string]any{
		"id":             user.ID,
		"email":          user.PrimaryEmail,
		"display_name":   user.DisplayName,
		"status":         user.Status,
		"role":           string(user.Role),
		"workos_subject": user.ProviderSubject,
	}
}

func requireAuth(service *auth.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := apiTokenPrincipal(r); ok {
			if holdToCredential(w, r, p.User.ID, service) {
				next.ServeHTTP(w, r)
			}
			return
		}
		if unsafeMethod(r.Method) {
			if err := service.ValidateBrowserRequest(r); err != nil {
				writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
				return
			}
		}
		user, session, err := service.AuthenticateRequest(r.Context(), r)
		if errors.Is(err, auth.ErrUnauthenticated) {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if errors.Is(err, auth.ErrSignInUnavailable) {
			writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "The sign-in provider is unavailable right now. Try again in a moment.", err)
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		if shouldRotateForRequest(r) && service.ShouldRotate(session) {
			rotated, err := service.RotateSession(r.Context(), session)
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
				return
			}
			session = rotated
			service.SetSessionCookies(w, session)
		}
		bindSupportOwner(r.Context(), user.ID)
		ctx := context.WithValue(auth.WithRequestSource(r.Context(), ""), authContextKey{}, principal{User: user, Session: session})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requireBrowserSession is requireAuth for console-only routes: an API token is refused, not passed through.
func requireBrowserSession(service *auth.Service, next http.Handler) http.Handler {
	session := requireAuth(service, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := apiTokenPrincipal(r); ok {
			writeError(w, r, http.StatusForbidden, "browser_session_required", "Use the console for this; API tokens cannot do it.")
			return
		}
		session.ServeHTTP(w, r)
	})
}

func requireAnyAuth(service *auth.Service, machines *auth.DeviceService, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := principalFromContext(r.Context()); ok && (p.APIToken != nil || p.MCP) {
			if holdToCredential(w, r, p.User.ID, machines) {
				next.ServeHTTP(w, r)
			}
			return
		}
		if token, ok := bearerToken(r); ok {
			client, err := machines.Authenticate(r.Context(), token)
			if err != nil {
				writeDeviceAuthenticationError(w, r, err)
				return
			}
			r, ok = clientMayCall(w, r, &client)
			if !ok {
				return
			}
			if client.RecipeID != "" && !recipeRoute(r, client.MachineID) {
				writeRecipeRouteRefusal(w, r)
				return
			}
			bindSupportOwner(r.Context(), client.User.ID)
			r = r.WithContext(clientContext(r.Context(), client))
			if holdToCredential(w, r, client.User.ID, machines, client.MachineID, client.SessionID) {
				next.ServeHTTP(w, r)
			}
			return
		}
		if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		requireAuth(service, next).ServeHTTP(w, r)
	})
}

func requireBearerAuth(machines *auth.DeviceService, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		client, err := machines.Authenticate(r.Context(), token)
		if err != nil {
			writeDeviceAuthenticationError(w, r, err)
			return
		}
		r, ok = clientMayCall(w, r, &client)
		if !ok {
			return
		}
		if client.RecipeID != "" && !recipeRoute(r, client.MachineID) {
			writeRecipeRouteRefusal(w, r)
			return
		}
		bindSupportOwner(r.Context(), client.User.ID)
		r = r.WithContext(clientContext(r.Context(), client))
		if holdToCredential(w, r, client.User.ID, machines, client.MachineID, client.SessionID) {
			next.ServeHTTP(w, r)
		}
	})
}

func writeOutsideTokenScope(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusForbidden, "outside_token_scope", "This API token's scope does not cover this request.")
}

func writeDeviceAuthenticationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, auth.ErrUnauthenticated) {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Client sign-in is unavailable right now. Try again in a moment.", err)
}

func requireScope(scope string, next http.Handler) http.Handler {
	return requireAnyScope([]string{scope}, next)
}

// requireAnyScope admits a client holding at least one of scopes.
func requireAnyScope(scopes []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if p.Client != nil && !slices.ContainsFunc(scopes, p.Client.HasScope) {
			writeError(w, r, http.StatusForbidden, "insufficient_scope", "You don’t have permission to do that. Sign in with an account or token that has access.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// A held wait must not rotate: the old cookie would stop working at once and the new one arrive only with the answer.
func shouldRotateForRequest(r *http.Request) bool {
	return !unsafeMethod(r.Method) && r.URL.Path != "/v1/auth/csrf" && r.URL.Path != MachineListEventsPath
}

func requireCSRF(service *auth.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := principalFromContext(r.Context()); ok && (p.Client != nil || p.APIToken != nil) {
			next.ServeHTTP(w, r)
			return
		}
		if unsafeMethod(r.Method) {
			if err := service.ValidateCSRF(r.Context(), r); err != nil {
				writeCSRFValidationError(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeCSRFValidationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, auth.ErrCSRF) {
		writeError(w, r, http.StatusForbidden, "csrf_failed", "This page is out of date. Reload it and try again.")
		return
	}
	writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Couldn’t verify this request right now. Try again in a moment.", err)
}

func bearerToken(r *http.Request) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

func principalFromContext(ctx context.Context) (principal, bool) {
	p, ok := ctx.Value(authContextKey{}).(principal)
	return p, ok
}

func unsafeMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// clientContext carries an authenticated CLI session; a session started from a recipe also
// carries the recipe, so machine authorizations check its reach and audit names it. A session made
// from an API token has the token's workspace selected, as the token itself (apiTokenAuth).
func clientContext(ctx context.Context, client auth.ClientPrincipal) context.Context {
	if client.APITokenID != "" {
		pin := teamOrPersonal(client.APITokenTeamID)
		ctx = db.WithCredential(ctx, client.User.ID, client.APITokenID)
		ctx = auth.WithAPIToken(audit.WithWorkspace(audit.WithAPIToken(ctx, client.APITokenID), activityWorkspace(client.User.ID, pin)), client.APITokenID)
		ctx = workspace.WithPin(workspace.WithContext(ctx, pin), pin)
		if client.APITokenScoped {
			ctx = auth.WithScopedToken(ctx, client.APITokenID)
		}
	}
	if client.RecipeID != "" {
		pin := teamOrPersonal(client.RecipeTeamID)
		ctx = auth.WithRecipe(audit.WithWorkspace(audit.WithRecipe(ctx, client.RecipeID), activityWorkspace(client.User.ID, pin)), client.RecipeID, client.MachineID)
		ctx = workspace.WithPin(ctx, pin)
	}
	return context.WithValue(auth.WithRequestSource(ctx, client.SessionID), authContextKey{}, principal{User: client.User, Client: &client})
}
