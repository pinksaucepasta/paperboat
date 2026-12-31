package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// refusalKey holds, for a request made with an API token, the code it was refused with.
type refusalKey struct{}

func noteRefusal(r *http.Request, code string) {
	if refused, ok := r.Context().Value(refusalKey{}).(*string); ok {
		*refused = code
	}
}

// apiTokenAuth authenticates "Authorization: Bearer pbat_…" before routing. The request then
// carries a principal acting as the token's creator, pinned to the token's workspace: no
// selector selects it, another selector is 403 workspace_unavailable. Other credentials pass
// through to the route's own authentication.
// Failed authentications are limited per client network (F21-14): a network out of attempts is
// refused before the database is asked.
func apiTokenAuth(tokens *apitokens.Service, failures *ratelimit.Limiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret, ok := bearerToken(r)
		if !ok || !strings.HasPrefix(secret, apitokens.SecretPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		if tokens == nil {
			writeAPITokenInvalid(w, r)
			return
		}
		client := "token:" + limitedAddress(r)
		if ok, wait := failures.Check(client); !ok {
			writeRateLimited(w, r, wait)
			return
		}
		token, err := tokens.Authenticate(r.Context(), secret)
		if errors.Is(err, apitokens.ErrInvalid) {
			failures.Allow(client)
			writeAPITokenInvalid(w, r)
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Couldn’t check your API token right now. Try again in a moment.", err)
			return
		}
		var refused string
		r = r.WithContext(context.WithValue(r.Context(), refusalKey{}, &refused))
		defer func() {
			if refused == "" {
				return
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			if err := tokens.Refused(ctx, token, refused); err != nil {
				//paperboat:allow-source-policy sensitive-log owner=httpapi reason=fixed-text-and-database-error-only
				slog.WarnContext(ctx, "a refused API token was not recorded", "error", err)
			}
		}()
		ctx := r.Context()
		if selection, ok := ctx.Value(workspaceQueryKey{}).(workspaceQuerySelection); ok && selection.present && selection.err == nil && selection.scope != token.Workspace {
			writeWorkspaceError(w, r, workspace.ErrForbidden)
			return
		}
		grant, ok := tokenMayCall(w, r, token.Limited, token.Permissions)
		if !ok {
			return
		}
		ctx = workspace.WithPin(workspace.WithContext(ctx, token.Workspace), token.Workspace)
		ctx = db.WithCredential(ctx, token.User.ID, token.TokenID)
		ctx = audit.WithWorkspace(audit.WithAPIToken(ctx, token.TokenID), activityWorkspace(token.User.ID, token.Workspace))
		ctx = context.WithValue(auth.WithAPIToken(ctx, token.TokenID), tokenGrantKey{}, grant)
		if grant.narrowed {
			ctx = auth.WithScopedToken(ctx, token.TokenID)
		}
		ctx = context.WithValue(ctx, authContextKey{}, principal{User: token.User, APIToken: &token})
		bindSupportOwner(ctx, token.User.ID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func writeAPITokenInvalid(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusUnauthorized, "api_token_invalid", "The API token is unknown, expired or revoked. Create a new one.")
}

// apiTokenPrincipal returns the authenticated principal when the request carries an API token.
func apiTokenPrincipal(r *http.Request) (principal, bool) {
	p, ok := principalFromContext(r.Context())
	return p, ok && p.APIToken != nil
}

type apiTokenJSON struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Workspace     string     `json:"workspace"`
	CreatedBy     string     `json:"created_by"`
	CreatedByName string     `json:"created_by_name"`
	CreatedAt     time.Time  `json:"created_at"`
	ExpiresAt     time.Time  `json:"expires_at"`
	LastUsedAt    *time.Time `json:"last_used_at,omitempty"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
	// Scope and Permissions are what a limited token may do; a token with neither may do what its person may.
	Scope       []policy.ScopeEntry   `json:"scope,omitempty"`
	Permissions auth.TokenPermissions `json:"permissions,omitempty"`
	// NeedsApproval: the team refuses the token until its person approves it after a company sign-in.
	NeedsApproval bool `json:"needs_approval,omitempty"`
	// Mine: the caller made it, so they are the one who can approve it.
	Mine bool `json:"mine"`
}

func apiTokenView(t apitokens.Token, account string) apiTokenJSON {
	return apiTokenJSON{ID: t.ID, Name: t.Name, Workspace: t.Workspace.ID, CreatedBy: t.CreatedBy, CreatedByName: t.CreatedByName, CreatedAt: t.CreatedAt,
		ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt, RevokedAt: t.RevokedAt, Scope: t.Scope, Permissions: t.Permissions, NeedsApproval: t.NeedsApproval, Mine: t.AccountID == account}
}

// withAPIToken reports whether the request is made with an API token or a session made from one.
func withAPIToken(r *http.Request) bool {
	p, _ := principalFromContext(r.Context())
	_, session := auth.APITokenFromContext(r.Context())
	return p.APIToken != nil || session
}

// apiTokenRequest resolves {ws} and the acting account. Neither a token nor a session made from one may
// create tokens: a new token could be wider than the scope or outlive the token.
func apiTokenRequest(w http.ResponseWriter, r *http.Request, create bool) (string, workspace.Scope, bool) {
	noStore(w)
	p, ok := principalFromContext(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return "", workspace.Scope{}, false
	}
	ws, err := workspace.Parse(r.PathValue("ws"))
	if err != nil {
		writeWorkspaceError(w, r, workspace.ErrInvalid)
		return "", workspace.Scope{}, false
	}
	if create && withAPIToken(r) {
		writeError(w, r, http.StatusForbidden, "forbidden", "API tokens cannot create API tokens. Sign in to create one.")
		return "", workspace.Scope{}, false
	}
	return p.User.ID, ws, true
}

func apiTokenCreate(tokens *apitokens.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ws, ok := apiTokenRequest(w, r, true)
		if !ok {
			return
		}
		limitEnvironmentJSON(w, r, 64<<10)
		var in struct {
			Name          string          `json:"name"`
			ExpiresInDays *int            `json:"expires_in_days"`
			Scope         json.RawMessage `json:"scope"`
			Permissions   json.RawMessage `json:"permissions"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		days := 0
		if in.ExpiresInDays != nil {
			if days = *in.ExpiresInDays; days == 0 {
				days = -1 // explicit 0 is out of range, not the default
			}
		}
		// A retry with the same Idempotency-Key returns the same token and secret (F21-12).
		token, secret, err := tokens.Create(r.Context(), account, ws, apitokens.CreateInput{Name: in.Name, ExpiresInDays: days, Scope: in.Scope, Permissions: in.Permissions}, r.Header.Get("Idempotency-Key"))
		if err != nil {
			writeAPITokenError(w, r, tokens, err)
			return
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: map[string]any{"api_token": apiTokenView(token, account), "secret": secret}})
	}
}

func apiTokenList(tokens *apitokens.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ws, ok := apiTokenRequest(w, r, false)
		if !ok {
			return
		}
		limit, limitErr := paging.Limit(r.URL.Query())
		if limitErr != nil {
			writeAPITokenError(w, r, tokens, apitokens.ErrInvalidPage)
			return
		}
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if len(q) > 160 || !utf8.ValidString(q) || strings.ContainsRune(q, 0) {
			writeAPITokenError(w, r, tokens, apitokens.ErrInvalidPage)
			return
		}
		ctx := workspace.WithInventoryFilters(r.Context(), workspace.InventoryFilters{Q: q})
		page, err := tokens.List(ctx, account, ws, r.URL.Query().Get("state"), limit, r.URL.Query().Get("cursor"))
		if err != nil {
			writeAPITokenError(w, r, tokens, err)
			return
		}
		out := make([]apiTokenJSON, 0, len(page.Items))
		for _, t := range page.Items {
			out = append(out, apiTokenView(t, account))
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: struct {
			paging.Page[apiTokenJSON]
			ActiveTotal int `json:"active_total"`
			EndedTotal  int `json:"ended_total"`
		}{paging.Page[apiTokenJSON]{Items: out, Total: &page.Total, NextCursor: page.NextCursor}, page.Active, page.Ended}})
	}
}

func apiTokenRevoke(tokens *apitokens.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ws, ok := apiTokenRequest(w, r, false)
		if !ok {
			return
		}
		token, err := tokens.Revoke(r.Context(), account, ws, r.PathValue("id"))
		if err != nil {
			writeAPITokenError(w, r, tokens, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"api_token": apiTokenView(token, account)}})
	}
}

// apiTokenApprove is the person's own word for a token of theirs: no token, session of a token or agent says it.
func apiTokenApprove(tokens *apitokens.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, ws, ok := apiTokenRequest(w, r, false)
		if !ok || !personOnly(w, r) {
			return
		}
		token, err := tokens.Approve(r.Context(), account, ws, r.PathValue("id"))
		if err != nil {
			writeAPITokenError(w, r, tokens, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"api_token": apiTokenView(token, account)}})
	}
}

func isPerson(r *http.Request) bool {
	p, ok := principalFromContext(r.Context())
	return ok && !p.MCP && db.Credential(r.Context()) == "" && (p.Client == nil || p.Client.RecipeID == "")
}

// personOnly refuses what only a person may say, in the console or in pb after their own sign-in.
func personOnly(w http.ResponseWriter, r *http.Request) bool {
	if !isPerson(r) {
		writeError(w, r, http.StatusForbidden, "person_required", "Only you can approve this, signed in to the console or pb. API tokens and AI agents cannot.")
		return false
	}
	return true
}

func writeAPITokenError(w http.ResponseWriter, r *http.Request, tokens *apitokens.Service, err error) {
	var scopeErr *apitokens.ScopeError
	var permissionErr *apitokens.PermissionError
	switch {
	case expectedHTTPErrorOnly(err, signinrules.ErrAddress):
		writeError(w, r, http.StatusForbidden, "address_not_allowed", addressNotAllowedMessage)
	case errors.As(err, &permissionErr):
		writeError(w, r, http.StatusUnprocessableEntity, "invalid_api_token_permissions", permissionErr.Error())
	case errors.As(err, &scopeErr):
		writeErrorDetails(w, r, http.StatusUnprocessableEntity, "invalid_api_token_scope", "The token scope is not valid.", map[string]any{"errors": scopeErr.Errors})
	case expectedHTTPErrorOnly(err, apitokens.ErrInvalidName):
		writeError(w, r, http.StatusBadRequest, "validation_failed", "A token name is 1-63 lowercase letters, digits, dots, underscores or dashes, like a tag name.")
	case expectedHTTPErrorOnly(err, apitokens.ErrInvalidLifetime):
		writeErrorDetails(w, r, http.StatusBadRequest, "validation_failed", fmt.Sprintf("Choose an expiry between 1 and %d days.", tokens.MaxLifetimeDays()), map[string]any{"max_expires_in_days": tokens.MaxLifetimeDays()})
	case expectedHTTPErrorOnly(err, apitokens.ErrNameTaken):
		writeError(w, r, http.StatusConflict, "api_token_name_taken", "You already have a token with this name in this workspace. Choose another name or revoke it.")
	case expectedHTTPErrorOnly(err, apitokens.ErrLimit):
		writeError(w, r, http.StatusConflict, "api_token_limit", "You have the maximum number of tokens in this workspace. Revoke one first.")
	case expectedHTTPErrorOnly(err, apitokens.ErrInvalidIdempotencyKey):
		writeError(w, r, http.StatusBadRequest, "validation_failed", apitokens.ErrInvalidIdempotencyKey.Error())
	case expectedHTTPErrorOnly(err, apitokens.ErrIdempotencyConflict):
		writeError(w, r, http.StatusConflict, "idempotency_conflict", "This Idempotency-Key was already used for a different API token request. Use a new key.")
	case expectedHTTPErrorOnly(err, apitokens.ErrInvalidPage):
		writeError(w, r, http.StatusBadRequest, "validation_failed", "Use limit 1-200 and the next_cursor of this list.")
	case expectedHTTPErrorOnly(err, apitokens.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "No such API token in this workspace.")
	case expectedHTTPErrorOnly(err, workspace.ErrInvalid), expectedHTTPErrorOnly(err, workspace.ErrForbidden):
		writeWorkspaceError(w, r, err)
	default:
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Couldn’t load API tokens right now. Try again in a moment.", err)
	}
}

// scopedTokenRoute is what a scoped API token may call, directly or through a pb session made
// from it: the reads in scopedTokenRead, the machine actions whose authorization checks the scope
// (machineaccess.HeldToCredential), the connection plumbing pb needs for them, and revoking an API
// token. Everything else is refused rather than widened.
func scopedTokenRoute(r *http.Request) bool {
	if r.URL.Path == mcpPath {
		return true // every request a tool makes comes back through apiTokenAuth on its own (mcpTokenRoutes)
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return scopedTokenRead(r.URL.Path)
	}
	p := r.URL.Path
	switch {
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/v1/workspaces/") && strings.Contains(p, "/api-tokens/"):
		return true // revoking only narrows; creating is refused for every token request
	case p == "/v1/auth/api-token-sessions", p == "/v1/peer-network/config", p == "/v1/peer-network/register":
		return true
	case p == "/v1/e2ee/bootstrap":
		return true // pb login registers the session's own endpoint certificate (EndpointID = this session)
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/v1/machines/") && strings.HasSuffix(p, "/network-latency") && strings.Count(p, "/") == 4:
		return true // the machine the session signed in on reports its relays (machineLatencyReport)
	}
	if r.Method != http.MethodPost {
		return false
	}
	if p == "/v1/native-private-access/grants" || p == "/v1/sends/prepare" || p == fileTransferReleasePath || p == operationAccessReleasePath ||
		p == "/v1/mcp-tool-calls" { // pb mcp adds its calls to the person's activity
		return true
	}
	parts := strings.Split(strings.TrimPrefix(p, "/v1/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "machines" && (parts[2] == "exec-descriptor" || parts[2] == "file-transfer-descriptor" || parts[2] == "ssh-certificate" || parts[2] == "ssh-descriptor" ||
		parts[2] == "connection-descriptor" || parts[2] == "terminal-sessions" || parts[2] == "events"):
		return true
	case len(parts) == 4 && parts[0] == "machines" && parts[2] == "events" && parts[3] == "wait":
		return true
	case len(parts) == 3 && parts[0] == "terminal-sessions" && parts[2] == "connection-descriptor":
		return true
	case len(parts) == 5 && parts[0] == "machines" && parts[2] == "terminal-sessions" && (parts[4] == "close" || parts[4] == "adopt"):
		return true
	}
	return false
}

// scopedTokenRead lists what a scoped API token may read: things a scope can name, whose lists leave out what it does not
// cover (auth.ScopedToken) and whose items answer as missing (holdToCredential), and what names nothing of the workspace. A
// new read is refused until it is added here with its filter.
func scopedTokenRead(path string) bool {
	switch path {
	case "/v1/me", "/v1/me/preferences", "/v1/workspaces", "/v1/client-configuration", "/v1/client/update-policy", "/v1/client-caps", "/v1/server-version",
		"/v1/edges", "/v1/edges/pair", "/v1/regions/own", "/v1/relays", "/v1/e2ee/root", "/v1/e2ee/pending-endpoints", "/v1/peer-keys", "/v1/environment-vault", "/v1/transfer-destination-default",
		"/v1/team-inbox/send-mode": // it checks the machines in its query (teaminbox.routeTx), as POST /v1/sends/prepare does those in its body
		return true
	case "/v1/machines/overview", "/v1/machines/running-counts", "/v1/machines/update-summary":
		return false // counts over every machine
	}
	parts := strings.Split(strings.TrimPrefix(path, "/v1/"), "/")
	switch parts[0] {
	case "machines":
		// What its managers decide about it, whom they decided it with and what stands near it on its network: no scope names these.
		return len(parts) < 3 || !slices.Contains([]string{"config-assignment", "config-rule", "maintenance-approvals", "private-access-policy", "discovered"}, parts[2])
	case "machine-services", "tunnels", "services", "endpoints", "schemas", "environment":
		return true
	case "terminal-sessions": // the rest is the console's
		return len(parts) == 1 || len(parts) == 3 && (parts[2] == "sharing" || parts[2] == "transfer-destination")
	case "teams":
		return len(parts) == 3 && (parts[2] == "recordings" || parts[2] == "recording-key")
	case "workspaces":
		return len(parts) == 3 && parts[2] == "api-tokens" // only itself
	}
	return false
}

// pathKind is what each id in a path names (workspace_sees_item, api_token_scope_sees_item; workspace: pathWorkspace).
// An endpoint is a machine, or the session itself.
var pathKind = map[string]string{"machine_id": "machine", "endpoint_id": "machine", "session_id": "terminal",
	"tunnel_id": "tunnel", "service_id": "service", "recording_id": "recording", "request_id": "inbox_request", "key_id": "access_key",
	"app_id": "machine", "enrollment_id": "enrollment", "team_id": "workspace", "ws": "workspace"}

// scopedPathHarmless are the path values that name nothing by themselves: they are read under one of the ids above, or
// are the same for everyone. TestScopedRoutesNameOnlyKnownIDs fails for a parameter in neither list.
var scopedPathHarmless = []string{"generation", "domain_id", "route_id", "file_id", "name"}

type credentialReader interface {
	CredentialSees(ctx context.Context, account, kind, id string) (bool, error)
}

// ownMachineAction are the POST actions on a machine that decide its workspace themselves: those that are true record a
// refusal and answer it as a missing machine (usermachines.machineForCapability). The last two finish the setup of the
// computer the session runs on, which a token's scope may not name; one set up with a team's token is the team's by then.
var ownMachineAction = map[string]bool{"exec-descriptor": true, "file-transfer-descriptor": true, "ssh-descriptor": true,
	"connection-descriptor": true, "terminal-sessions": true, "machine-installations": false, "control-credentials": false}

// holdToCredential holds a request made with an API token (directly, or through a pb session made from it) or by a
// recipe session to its workspace and the token's scope, on every route and method: another workspace named in the
// path or the selector is refused, and an id the credential does not cover becomes one nothing has, so it answers as
// what does not exist. own is the machine a pb session signed in on, then the session: it always sees both (a team's
// token the machine only while it is the team's). The authentication wrappers call it inside the mux, where the path values are known. False: it answered the request.
func holdToCredential(w http.ResponseWriter, r *http.Request, account string, reader credentialReader, own ...string) bool {
	pin, pinned := workspace.Pinned(r.Context())
	if !pinned {
		return true
	}
	if namesOtherWorkspace(r, pin) {
		writeOtherWorkspace(w, r, pin)
		return false
	}
	sees := func(kind, id string) (bool, bool) {
		sees, err := reader.CredentialSees(r.Context(), account, kind, id)
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "authorization_unavailable", "Couldn’t check your API token right now. Try again in a moment.", err)
		}
		return sees, err == nil
	}
	path := r.URL.Path
	_, token := auth.APITokenFromContext(r.Context())
	isOwn := func(id string) (bool, bool) {
		if !slices.Contains(own, id) || !token || pin.TeamID == "" || id != own[0] {
			return slices.Contains(own, id), true
		}
		return sees("team_machine", id)
	}
	// A team's token never writes its person's own ENV, nor a token reaches that of a machine outside its workspace.
	if kind := r.PathValue("owner_kind") + r.PathValue("kind"); pin.TeamID != "" && unsafeMethod(r.Method) && strings.HasPrefix(path, "/v1/environment/scopes/") && kind != "team" {
		writeOtherWorkspace(w, r, pin)
		return false
	}
	if id := r.PathValue("machine_id"); id != "" && strings.HasPrefix(path, "/v1/environment/layers/") {
		covered, ok := isOwn(id)
		if ok && !covered {
			covered, ok = sees("machine", id)
		}
		if ok && !covered {
			writeOtherWorkspace(w, r, pin)
		}
		if !covered || !ok {
			return false
		}
	}
	if strings.HasPrefix(path, "/v1/environment") {
		if !auth.ScopedToken(r.Context()).Valid {
			return true
		}
		covered, ok := sees("env", "")
		if ok && !covered {
			writeOutsideTokenScope(w, r)
		}
		return covered && ok
	}
	hide := func(name, kind string) bool {
		id := r.PathValue(name)
		always, listed := ownMachineAction[path[strings.LastIndexByte(path, '/')+1:]]
		ownAction := listed && (always || pin.TeamID == "") && name == "machine_id" && r.Method == http.MethodPost
		if id == "" || kind == "workspace" || ownAction {
			return true
		}
		if kind == "machine" {
			if mine, ok := isOwn(id); mine || !ok {
				return ok
			}
			if token && pin.TeamID != "" && listed && !always {
				kind = "team_machine" // setting a computer up is for the team's own
			}
		}
		covered, ok := sees(kind, id)
		if ok && !covered {
			noteRefusal(r, "outside_token_scope") // answered as missing, yet refused
			r.SetPathValue(name, missingID(id))
		}
		return ok
	}
	for name, kind := range pathKind {
		if !hide(name, kind) {
			return false
		}
	}
	return hide("resource_id", r.PathValue("resource_kind")) // a viewer policy's tunnel
}

// missingID is an id of the same form that nothing has: random digits and letters after the prefix.
func missingID(id string) string {
	random := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	out := []byte(id)
	for i, n := strings.LastIndexByte(id, '_')+1, 0; i < len(out); i, n = i+1, n+1 {
		c := random[n%len(random)]
		switch {
		case out[i] >= '0' && out[i] <= '9':
			out[i] = '0' + c%10
		case out[i] >= 'a' && out[i] <= 'z':
			out[i] = 'a' + c%6
		case out[i] >= 'A' && out[i] <= 'Z':
			out[i] = 'A' + c%6
		}
	}
	return string(out)
}

// apiTokenSessionCreate exchanges an API token (the request's bearer) for a token-backed CLI
// session of its creator: pb signs in with a token this way (PLAN F18-06).
func apiTokenSessionCreate(machines *auth.DeviceService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		p, ok := apiTokenPrincipal(r)
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "api_token_required", "Send the API token as Authorization: Bearer to start a session with it.")
			return
		}
		var in struct {
			ClientLabel       string `json:"client_label"`
			DeviceType        string `json:"device_type"`
			OS                string `json:"os"`
			EnrolledMachineID string `json:"enrolled_machine_id,omitempty"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		out, err := machines.StartAPITokenSession(r.Context(), auth.APITokenSessionRequest{TokenID: p.APIToken.TokenID, Account: p.User.ID, Label: in.ClientLabel, DeviceType: in.DeviceType, OS: in.OS, EnrolledMachineID: strings.TrimSpace(in.EnrolledMachineID)})
		if writeSDKLimitError(w, r, err) {
			return
		}

		if errors.Is(err, auth.ErrAPITokenUnusable) {
			writeAPITokenInvalid(w, r)
			return
		}
		if writeDeviceError(w, r, err) {
			return
		}
		writeTokenSet(w, out)
	}
}
