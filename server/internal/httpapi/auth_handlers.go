package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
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

func workOSState(service *auth.Service) http.HandlerFunc {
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

func workOSCallback(service *auth.Service) http.HandlerFunc {
	type request struct {
		Code        string `json:"code"`
		RedirectURI string `json:"redirect_uri"`
		State       string `json:"state"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if err := service.ValidateBrowserRequest(r); err != nil {
			writeError(w, r, http.StatusForbidden, "origin_failed", "Browser origin validation failed.")
			return
		}
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		if err := service.ValidateOAuthState(r, body.State); err != nil {
			writeError(w, r, http.StatusForbidden, "oauth_state_failed", "OAuth state validation failed.")
			return
		}
		user, session, err := service.VerifyCallback(r.Context(), auth.CallbackInput{
			Code:        body.Code,
			RedirectURI: body.RedirectURI,
			State:       body.State,
		})
		if err != nil {
			writeWorkOSCallbackFailure(w, r, err)
			return
		}
		service.ClearOAuthStateCookie(w)
		service.SetSessionCookies(w, session)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: mePayload(user)})
	}
}

func writeWorkOSCallbackFailure(w http.ResponseWriter, r *http.Request, err error) {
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
	var verification *auth.WorkOSVerificationError
	if errors.As(err, &verification) && verification.Reason == "email_not_verified" {
		logHTTPRejection(r, http.StatusForbidden, "email_not_verified", err)
		writeError(w, r, http.StatusForbidden, "email_not_verified", "Verify your email address, then sign in again.")
		return
	}
	if errors.Is(err, auth.ErrWorkOSImpersonation) || errors.As(err, &verification) && verification.HTTPStatus == http.StatusBadRequest {
		logHTTPRejection(r, http.StatusUnauthorized, "auth_callback_failed", err)
		writeError(w, r, http.StatusUnauthorized, "auth_callback_failed", "Authentication callback could not be verified.", err)
		return
	}
	if errors.As(err, &verification) {
		writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "Authentication provider is temporarily unavailable. Please retry.", err)
		return
	}
	writeError(w, r, http.StatusInternalServerError, "auth_callback_failed", "Authentication callback could not be completed.", err)
}

func logout(service *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := service.ValidateBrowserRequest(r); err != nil {
			writeError(w, r, http.StatusForbidden, "origin_failed", "Browser origin validation failed.")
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

func me(_ *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: mePayload(p.User)})
	}
}

func mePayload(user auth.User) map[string]any {
	return map[string]any{
		"id":             user.ID,
		"email":          user.PrimaryEmail,
		"display_name":   user.DisplayName,
		"status":         user.Status,
		"role":           string(user.Role),
		"workos_subject": user.WorkOSSubject,
	}
}

func requireAuth(service *auth.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := apiTokenPrincipal(r); ok {
			next.ServeHTTP(w, r)
			return
		}
		if unsafeMethod(r.Method) {
			if err := service.ValidateBrowserRequest(r); err != nil {
				writeError(w, r, http.StatusForbidden, "origin_failed", "Browser origin validation failed.")
				return
			}
		}
		user, session, err := service.AuthenticateRequest(r.Context(), r)
		if errors.Is(err, auth.ErrUnauthenticated) {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if errors.Is(err, auth.ErrWorkOSTemporarilyUnavailable) {
			writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "Authentication provider is temporarily unavailable. Please retry.", err)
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
		ctx := context.WithValue(r.Context(), authContextKey{}, principal{User: user, Session: session})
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
			if hideOutOfScope(w, r, machines) {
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
			if client.APITokenScoped && !admitScopedSession(w, r, client) {
				return
			}
			if client.RecipeID != "" && !recipeRoute(r, client.MachineID) {
				writeRecipeRouteRefusal(w, r)
				return
			}
			bindSupportOwner(r.Context(), client.User.ID)
			r = r.WithContext(clientContext(r.Context(), client))
			if hideOutOfScope(w, r, machines, client.MachineID, client.SessionID) {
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
		if client.APITokenScoped && !admitScopedSession(w, r, client) {
			return
		}
		if client.RecipeID != "" && !recipeRoute(r, client.MachineID) {
			writeRecipeRouteRefusal(w, r)
			return
		}
		bindSupportOwner(r.Context(), client.User.ID)
		r = r.WithContext(clientContext(r.Context(), client))
		if hideOutOfScope(w, r, machines, client.MachineID, client.SessionID) {
			next.ServeHTTP(w, r)
		}
	})
}

// admitScopedSession holds a pb session of a scoped API token to the token's routes and, as apiTokenAuth does for the
// token itself, to its workspace: no selector selects it (clientContext), another one is refused.
func admitScopedSession(w http.ResponseWriter, r *http.Request, client auth.ClientPrincipal) bool {
	if !scopedTokenRoute(r) {
		writeError(w, r, http.StatusForbidden, "outside_token_scope", "This API token's scope does not cover this request.")
		return false
	}
	if selected, present := workspace.FromContext(r.Context()); present && selected != teamOrPersonal(client.APITokenTeamID) {
		writeWorkspaceError(w, r, workspace.ErrForbidden)
		return false
	}
	return true
}

func writeDeviceAuthenticationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, auth.ErrUnauthenticated) {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Client authentication is temporarily unavailable. Please retry.", err)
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
			writeError(w, r, http.StatusForbidden, "insufficient_scope", "The client is not authorized for this operation.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func shouldRotateForRequest(r *http.Request) bool {
	return !unsafeMethod(r.Method) && r.URL.Path != "/v1/auth/csrf"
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
		writeError(w, r, http.StatusForbidden, "csrf_failed", "CSRF validation failed.")
		return
	}
	writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "CSRF verification is temporarily unavailable. Please retry.", err)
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
// carries the recipe, so machine authorizations check its reach, audit names it, and the session
// acts only in the recipe's workspace.
func clientContext(ctx context.Context, client auth.ClientPrincipal) context.Context {
	if client.APITokenID != "" {
		ctx = auth.WithAPIToken(audit.WithAPIToken(ctx, client.APITokenID), client.APITokenID)
		if client.APITokenScoped {
			ctx = workspace.WithContext(auth.WithScopedToken(ctx, client.APITokenID), teamOrPersonal(client.APITokenTeamID))
		}
	}
	if client.RecipeID != "" {
		ctx = auth.WithRecipe(audit.WithRecipe(ctx, client.RecipeID), client.RecipeID, client.MachineID)
		ctx = context.WithValue(ctx, recipeWorkspaceKey{}, recipeWorkspace(&client))
	}
	return context.WithValue(ctx, authContextKey{}, principal{User: client.User, Client: &client})
}
