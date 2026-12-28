package httpapi

import (
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"net/url"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
)

func githubStatus(service *pbgithub.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		status, err := service.Status(r.Context(), p.User.ID)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: status})
	}
}

func githubOAuthStart(authService *auth.Service, service *pbgithub.Service) http.HandlerFunc {
	type request struct {
		RedirectURI string `json:"redirect_uri"`
		ReturnTo    string `json:"return_to"`
		// AccountID finishes or repairs an account already connected; without it another one is added.
		AccountID string `json:"account_id"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		if body.ReturnTo != "" && !consolePath(body.ReturnTo) {
			writeError(w, r, http.StatusBadRequest, "invalid_return_to", "return_to must be a console path such as /config.")
			return
		}
		state, err := authService.NewOAuthState()
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		url, err := service.ConnectURL(r.Context(), p.User.ID, state, body.RedirectURI, body.AccountID)
		if errors.Is(err, pbgithub.ErrClientNotConfigured) {
			writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "GitHub OAuth is not configured.", err)
			return
		}
		if writeGitHubAccountRefusal(w, r, err) {
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		authService.SetOAuthStateCookie(w, state)
		setGitHubReturnTo(w, body.ReturnTo)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"state": state, "authorization_url": url}})
	}
}

func githubOAuthCallback(authService *auth.Service, service *pbgithub.Service) http.HandlerFunc {
	type request struct {
		Code        string `json:"code"`
		RedirectURI string `json:"redirect_uri"`
		State       string `json:"state"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		if err := authService.ValidateOAuthState(r, body.State); err != nil {
			writeError(w, r, http.StatusForbidden, "oauth_state_failed", "This sign-in expired or didn’t start in this browser. Start signing in again.")
			return
		}
		if body.RedirectURI == "" {
			body.RedirectURI = service.DefaultCallbackURL()
		}
		returnTo := gitHubReturnTo(r)
		connection, err := service.CompleteConnect(r.Context(), p.User.ID, body.State, body.Code, body.RedirectURI)
		if err != nil {
			writeGitHubOAuthFailure(w, r, err)
			return
		}
		authService.ClearOAuthStateCookie(w)
		setGitHubReturnTo(w, "")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: struct {
			pbgithub.Connection
			ReturnTo string `json:"return_to,omitempty"`
		}{connection, returnTo}})
	}
}

// githubOAuthBrowserCallback is where GitHub sends the browser after a connection started in the console or by
// pb. The browser carries no console session on the API origin, so it is sent on to the
// console's callback page, which completes the exchange through POST /v1/github/oauth/callback
// with the user's session and the state cookie set at start. No body is ever shown here.
func githubOAuthBrowserCallback(service *pbgithub.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		query := url.Values{}
		for _, key := range []string{"code", "state", "error", "setup_action"} {
			if value := r.URL.Query().Get(key); value != "" && len(value) <= 512 {
				query.Set(key, value)
			}
		}
		http.Redirect(w, r, service.ConsoleOrigin()+"/github/callback?"+query.Encode(), http.StatusSeeOther)
	}
}

const githubReturnToCookie = "pb_github_return_to"

// consolePath accepts only a same-origin console path: no scheme, host or backslash tricks.
func consolePath(path string) bool {
	return len(path) <= 256 && strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") &&
		!strings.ContainsAny(path, "\\\r\n\t")
}

func setGitHubReturnTo(w http.ResponseWriter, path string) {
	cookie := &http.Cookie{Name: githubReturnToCookie, Value: url.QueryEscape(path), Path: "/",
		MaxAge: 600, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}
	if path == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(w, cookie)
}

func gitHubReturnTo(r *http.Request) string {
	cookie, err := r.Cookie(githubReturnToCookie)
	if err != nil {
		return ""
	}
	path, err := url.QueryUnescape(cookie.Value)
	if err != nil || !consolePath(path) {
		return ""
	}
	return path
}

// githubConnectToken connects the GitHub account a pasted access token belongs to, on a server without a GitHub app. The
// token is never answered, logged or put in an error.
func githubConnectToken(service *pbgithub.Service) http.HandlerFunc {
	type request struct {
		Token string `json:"token"`
		// LinkID and LinkToken answer pb's request, from its console link.
		LinkID    string `json:"link_id"`
		LinkToken string `json:"link_token"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var body request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Token == "" {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must carry the access token.")
			return
		}
		connection, err := service.ConnectToken(r.Context(), p.User.ID, body.Token, pbgithub.NativeLinkProof{ID: body.LinkID, Token: body.LinkToken})
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, SuccessResponse{Data: connection})
		case errors.Is(err, pbgithub.ErrClientNotConfigured):
			NotOnThisServer(w, r)
		case writeGitHubTokenRefusal(w, r, err, "Read and write"):
		case expectedHTTPErrorOnly(err, pbgithub.ErrIdentityLinkedToAnotherUser):
			writeGitHubOAuthFailure(w, r, err)
		case errors.Is(err, pbgithub.ErrNativeLink), errors.Is(err, pbgithub.ErrNativeLinkOtherAccount), errors.Is(err, pbgithub.ErrNativeLinkExpired), errors.Is(err, pbgithub.ErrNativeLinkUsed):
			writeNativeLinkFailure(w, r, err)
		default:
			writeError(w, r, http.StatusServiceUnavailable, "github_unavailable", "GitHub could not be asked. Try again in a moment.", err)
		}
	}
}

// writeGitHubTokenRefusal answers what is wrong with a pasted access token, a person's or a team's. It names the settings on
// GitHub's page, for when that page does not come filled in; contents is the permission this token needs.
func writeGitHubTokenRefusal(w http.ResponseWriter, r *http.Request, err error, contents string) bool {
	settings := "set Repository access to Only select repositories with your private config repository, and the Contents permission to " + contents + "."
	switch {
	case errors.Is(err, pbgithub.ErrTokenClassic):
		writeError(w, r, http.StatusBadRequest, "github_token_classic", "This is a classic token, which reaches everything in your GitHub account. Make a fine-grained token on GitHub: "+settings)
	case errors.Is(err, pbgithub.ErrTokenRefused):
		writeError(w, r, http.StatusBadRequest, "github_token_refused", "GitHub does not accept this token. Copy the whole token, which starts with github_pat_, or make a new one: "+settings)
	case errors.Is(err, pbgithub.ErrTokenNoRepositories):
		writeError(w, r, http.StatusBadRequest, "github_token_no_repositories", "This token reaches no private repository. On GitHub, "+settings+" An organization may have to approve the token first.")
	default:
		return false
	}
	return true
}

// githubDisconnect forgets one of the person's GitHub accounts. The OAuth grant itself stays listed in that account's
// GitHub settings until they remove it there.
func githubDisconnect(service *pbgithub.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		status, err := service.Disconnect(r.Context(), p.User.ID, r.PathValue("account_id"))
		if writeGitHubAccountRefusal(w, r, err) {
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: status})
	}
}

// writeGitHubAccountRefusal answers what the person can change about their GitHub accounts.
func writeGitHubAccountRefusal(w http.ResponseWriter, r *http.Request, err error) bool {
	var inUse pbgithub.ConnectionInUseError
	switch {
	case errors.As(err, &inUse):
		writeError(w, r, http.StatusConflict, "github_connection_in_use", "A machine syncs with "+inUse.Repository+" through this GitHub account. Choose another repository for it or turn off its config sync first.")
	case expectedHTTPErrorOnly(err, pbgithub.ErrAccountNotFound):
		writeError(w, r, http.StatusNotFound, "github_account_not_found", "This GitHub account is not connected.")
	default:
		return false
	}
	return true
}

func writeGitHubOAuthFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case expectedHTTPErrorOnly(err, pbgithub.ErrMissingScopes):
		logHTTPRejection(r, http.StatusForbidden, "github_scope_denied", err)
		writeError(w, r, http.StatusForbidden, "github_scope_denied", "GitHub authorization is missing required scopes.")
	case expectedHTTPErrorOnly(err, pbgithub.ErrIdentityLinkedToAnotherUser):
		logHTTPRejection(r, http.StatusConflict, "github_identity_conflict", err)
		writeError(w, r, http.StatusConflict, "github_identity_conflict", "This GitHub account is already connected to another Paperboat user.")
	case expectedHTTPErrorOnly(err, pbgithub.ErrNativeLink):
		logHTTPRejection(r, http.StatusGone, "github_link_expired", err)
		writeError(w, r, http.StatusGone, "github_link_expired", "This GitHub connection request has expired. Start it again from the Paperboat CLI.")
	case githubOAuthCredentialRejected(err):
		logHTTPRejection(r, http.StatusUnauthorized, "github_oauth_failed", err)
		writeError(w, r, http.StatusUnauthorized, "github_oauth_failed", "GitHub OAuth callback could not be verified.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "GitHub OAuth is temporarily unavailable. Please retry the connection.", err)
	}
}

// Only the provider's finite invalid-code/unauthorized statuses preserve the
// existing OAuth rejection response. A joined status plus another failure is
// operational and stays on the captured 503 path.
func githubOAuthCredentialRejected(err error) bool {
	providerErr, ok := err.(pbgithub.APIError)
	return ok && providerErr.OAuthCredentialRejected()
}

func githubRepositories(service *pbgithub.Service) http.HandlerFunc {
	type repositoryResponse struct {
		Owner         string `json:"owner"`
		Name          string `json:"name"`
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
		CloneURL      string `json:"clone_url"`
		HTMLURL       string `json:"html_url"`
		Private       bool   `json:"private"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		query, valid := readCursorInventoryQuery(w, r, nil)
		if !valid {
			return
		}
		if query.Q != "" || query.Owner != "" || r.URL.Query().Has("offset") {
			writeError(w, r, 400, "invalid_inventory_query", "Use cursor and limit between 1 and 200.")
			return
		}
		page, err := service.RepositoryInventory(r.Context(), p.User.ID, r.URL.Query().Get("cursor"), query.Limit, false)
		switch {
		case errors.Is(err, pbgithub.ErrNotConnected):
			writeError(w, r, http.StatusConflict, "github_required", "Connect GitHub before listing repositories.")
			return
		case errors.Is(err, pbgithub.ErrRepoNotFound):
			writeError(w, r, http.StatusBadRequest, "invalid_inventory_query", "This cursor is not valid. Start again without one.")
			return
		case err != nil:
			writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "GitHub repositories could not be loaded.", err)
			return
		}
		out := make([]repositoryResponse, 0, len(page.Items))
		for _, repo := range page.Items {
			out = append(out, repositoryResponse{
				Owner:         repo.Owner,
				Name:          repo.Name,
				FullName:      repo.Owner + "/" + repo.Name,
				DefaultBranch: repo.DefaultBranch,
				CloneURL:      repo.CloneURL,
				HTMLURL:       repo.HTMLURL,
				Private:       repo.Private,
			})
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: struct {
			paging.Page[repositoryResponse]
			Failed []pbgithub.AccountFailure `json:"failed_accounts"`
		}{paging.Page[repositoryResponse]{Items: out, NextCursor: page.NextCursor}, page.Failed}})
	}
}

// writeGitHubAppNotInstalled answers a request that needs the GitHub App on the account with where to install it.
func writeGitHubAppNotInstalled(w http.ResponseWriter, r *http.Request, err error) bool {
	var missing pbgithub.AppNotInstalledError
	if !errors.As(err, &missing) {
		return false
	}
	writeError(w, r, http.StatusConflict, "github_app_not_installed",
		"The Paperboat app is not installed on your GitHub account. Choose Connect GitHub at "+missing.ConnectAt+" and try again.")
	return true
}
