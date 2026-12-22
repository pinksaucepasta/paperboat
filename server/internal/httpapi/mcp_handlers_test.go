package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

type stubMCPAuth struct{ err error }

func (s stubMCPAuth) Verify(context.Context, string) (mcpauth.Claims, error) {
	return mcpauth.Claims{Subject: "user_mcp", ConsentID: "consent", ClientID: "client"}, nil
}

func (s stubMCPAuth) Grant(context.Context, mcpauth.Claims) (mcpauth.Grant, error) {
	return mcpauth.Grant{User: auth.User{ID: "user_mcp", Status: "active"}, ConsentID: "consent", ClientID: "client"}, s.err
}

func mcpTestConfig() config.Config {
	cfg := config.Default()
	cfg.HTTP.PublicBaseURL = "https://api.example.test"
	cfg.MCP.AuthorizationServer = "https://auth.example.test/"
	return cfg
}

func mcpTestRouter(cfg config.Config, verifier MCPTokenVerifier, authorizer MCPAuthorizer) http.Handler {
	return NewRouter(Options{Config: cfg, MCPVerifier: verifier, MCPAuthorizer: authorizer, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

const mcpListToolsBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`

func postMCP(handler http.Handler, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, mcpPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestMCPProtectedResourceMetadata(t *testing.T) {
	handler := mcpTestRouter(mcpTestConfig(), stubMCPAuth{}, stubMCPAuth{})
	for _, path := range []string{"/.well-known/oauth-protected-resource/v1/mcp", "/.well-known/oauth-protected-resource"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var doc struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
			BearerMethods        []string `json:"bearer_methods_supported"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &doc) != nil {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
		if doc.Resource != "https://api.example.test/v1/mcp" || !slices.Equal(doc.AuthorizationServers, []string{"https://auth.example.test"}) || !slices.Equal(doc.BearerMethods, []string{"header"}) {
			t.Fatalf("GET %s = %+v", path, doc)
		}
	}
}

func TestMCPEndpointOffWithoutConfiguration(t *testing.T) {
	handler := mcpTestRouter(config.Default(), nil, nil)
	if rec := postMCP(handler, "", mcpListToolsBody); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /v1/mcp without MCP configuration = %d", rec.Code)
	}
}

func TestMCPChallenges(t *testing.T) {
	cfg := mcpTestConfig()
	metadata := `resource_metadata="https://api.example.test/.well-known/oauth-protected-resource/v1/mcp"`
	rec := postMCP(mcpTestRouter(cfg, stubMCPAuth{}, stubMCPAuth{}), "", mcpListToolsBody)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer "+metadata {
		t.Fatalf("no token = %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	for name, tc := range map[string]struct {
		err       error
		status    int
		challenge string
	}{
		"invalid token":       {mcpauth.ErrInvalidToken, http.StatusUnauthorized, "Bearer " + metadata + `, error="invalid_token"`},
		"ended authorization": {mcpauth.ErrAuthorizationEnded, http.StatusUnauthorized, "Bearer " + metadata + `, error="invalid_token"`},
		"no account":          {mcpauth.ErrNoAccount, http.StatusForbidden, ""},
		"keys unavailable":    {mcpauth.ErrKeysUnavailable, http.StatusServiceUnavailable, ""},
	} {
		rec := postMCP(mcpTestRouter(cfg, stubMCPAuth{}, stubMCPAuth{err: tc.err}), "token", mcpListToolsBody)
		if rec.Code != tc.status || rec.Header().Get("WWW-Authenticate") != tc.challenge {
			t.Errorf("%s = %d %q %s", name, rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body.String())
		}
	}
}

// verifyOnly refuses every token but one.
type verifyOnly struct {
	stubMCPAuth
	good string
}

func (v verifyOnly) Verify(ctx context.Context, token string) (mcpauth.Claims, error) {
	if token != v.good {
		return mcpauth.Claims{}, mcpauth.ErrInvalidToken
	}
	return v.stubMCPAuth.Verify(ctx, token)
}

// Hosted agents of many people share an address: bad or expired tokens from it must not refuse anyone else there, and
// an agent with an expired token always gets the 401 that makes it refresh.
func TestMCPBadTokensDoNotLockOutTheirAddress(t *testing.T) {
	cfg := mcpTestConfig()
	handler := mcpTestRouter(cfg, verifyOnly{good: "good"}, stubMCPAuth{})
	for i := range 3 * (cfg.RateLimits.TokenFailuresBurst + cfg.RateLimits.TokenFailuresPerMinute) {
		if rec := postMCP(handler, "expired", mcpListToolsBody); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Header().Get("WWW-Authenticate"), `error="invalid_token"`) {
			t.Fatalf("bad token %d = %d %q, want 401 with a challenge", i+1, rec.Code, rec.Header().Get("WWW-Authenticate"))
		}
	}
	if rec := postMCP(handler, "good", mcpListToolsBody); rec.Code != http.StatusOK {
		t.Fatalf("a good token from the same address = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMCPRateLimitsEachAccount(t *testing.T) {
	cfg := mcpTestConfig()
	cfg.RateLimits.MCPCallsPerMinute, cfg.RateLimits.MCPCallsBurst = 1, 2
	handler := mcpTestRouter(cfg, stubMCPAuth{}, stubMCPAuth{})
	for i, want := range []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests} {
		rec := postMCP(handler, "token", mcpListToolsBody)
		if rec.Code != want {
			t.Fatalf("request %d = %d %s, want %d", i+1, rec.Code, rec.Body.String(), want)
		}
		if want == http.StatusTooManyRequests && rec.Header().Get("Retry-After") == "" {
			t.Fatal("429 without Retry-After")
		}
	}
}

func TestMCPRefusesBatches(t *testing.T) {
	rec := postMCP(mcpTestRouter(mcpTestConfig(), stubMCPAuth{}, stubMCPAuth{}), "token", "["+mcpListToolsBody+"]")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("batch = %d %s", rec.Code, rec.Body.String())
	}
}

// What a person can allow is exactly what hosted tools need beyond reading, and each scope is one the API knows.
func TestHostedToolsets(t *testing.T) {
	if got, want := hostedToolsets(), []string{"access", "account", "machines", "network", "previews", "sessions", "team", "tunnels"}; !slices.Equal(got, want) {
		t.Errorf("toolsets a person can allow = %v, want %v (the console names each: console/lib/mcp-agents.ts)", got, want)
	}
	known := []string{"machines:connect", "tunnels:write", "previews:write", "account:read"}
	for _, tool := range mcpcatalog.Shared() {
		for _, scope := range strings.Fields(tool.Scope) {
			if !slices.Contains(known, scope) {
				t.Errorf("%s needs the scope %q", tool.Name, scope)
			}
		}
	}
}

// A web page of another site gets no answer, even with a token; the endpoint's address can only leave tools out.
func TestMCPOriginAndAddressOptions(t *testing.T) {
	cfg := mcpTestConfig()
	cfg.HTTP.BrowserLoginOrigin = "https://console.example.test"
	handler := mcpTestRouter(cfg, stubMCPAuth{}, stubMCPAuth{})
	post := func(origin, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, mcpPath+query, strings.NewReader(mcpListToolsBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		req.Header.Set("Authorization", "Bearer token")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	for origin, want := range map[string]int{"": 200, "https://console.example.test": 200, "https://evil.example.test": 403, "null": 403} {
		if rec := post(origin, ""); rec.Code != want {
			t.Errorf("origin %q = %d, want %d", origin, rec.Code, want)
		}
	}
	for query, want := range map[string]string{"?readonly=1&toolsets=tunnels": "tunnel_list tunnel_get", "?tools=team_*": "team_get team_invite", "?tool_search=1": "overview run_change_tool run_read_tool tool_search"} {
		var out struct {
			Result struct {
				Tools      []struct{ Name string }
				CacheScope string `json:"cacheScope"`
			}
		}
		rec := post("", query)
		var names []string
		if json.Unmarshal(rec.Body.Bytes(), &out) == nil {
			for _, tool := range out.Result.Tools {
				names = append(names, tool.Name)
			}
		}
		wanted := strings.Fields(want)
		slices.Sort(names)
		slices.Sort(wanted)
		if !slices.Equal(names, wanted) {
			t.Errorf("%s lists %v, want %v: %s", query, names, wanted, rec.Body)
		}
	}
	if rec := post("", "?toolsets=nope"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "nope") {
		t.Errorf("an unknown toolset = %d %s", rec.Code, rec.Body)
	}
}

// The agent's name comes from every request (2026-07-28) or from initialize, never from another call's arguments.
func TestMCPSentClientName(t *testing.T) {
	for body, want := range map[string]string{
		`{"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/clientInfo":{"name":"New\u202e Agent"}}}}`: "New Agent",
		`{"method":"initialize","params":{"clientInfo":{"name":"Old Agent"}}}`:                                         "Old Agent",
		`{"method":"tools/call","params":{"clientInfo":{"name":"x"}}}`:                                                 "",
		`nonsense`: "",
	} {
		if got := mcpSentClientName([]byte(body)); got != want {
			t.Errorf("%s = %q, want %q", body, got, want)
		}
	}
}

// A replay carries the caller's scopes, never reaches the person's own agent routes, and keeps a refusal's code.
func TestMCPReplay(t *testing.T) {
	var seen *http.Request
	routes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		if r.URL.Path == "/v1/refused" {
			writeError(w, r, http.StatusConflict, "generation_conflict", "Someone else changed it.")
			return
		}
		w.Header().Set("ETag", `"v2"`)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]string{"a": "b"}})
	})
	call := mcpReplay(routes, principal{MCP: true}, "")
	answer, err := call(t.Context(), "acme", mcpcatalog.Request{Method: "PATCH", Path: "/v1/tunnels/a%2Fb", Body: map[string]string{"x": "y"}, IfMatch: `"v1"`, IdempotencyKey: "k"})
	if err != nil || answer.ETag != `"v2"` || string(answer.Data) != `{"a":"b"}` || seen.URL.Query().Get("workspace") != "acme" || seen.Header.Get("If-Match") != `"v1"` || seen.Header.Get("Idempotency-Key") != "k" {
		t.Fatalf("%+v %v %v", answer, err, seen.URL)
	}
	var refused *mcpcatalog.Error
	if _, err := call(t.Context(), "personal", mcpcatalog.Request{Method: "GET", Path: "/v1/refused"}); !errors.As(err, &refused) || refused.Code != "generation_conflict" || refused.Status != 409 {
		t.Errorf("a refusal = %v", err)
	}
	seen = nil
	for _, path := range []string{"/v1/mcp", "/v1/mcp-clients", "/v1/mcp-clients/x", "/v1/mcp-approvals/x/approve", "/v1/mcp-tool-calls", "/v1/auth/session", "/v1/api-tokens", "/v1/workspaces/x/api-tokens", "/v1/a/../mcp", "/admin", "https://example.test/v1/machines", "/v1/machines?workspace=x", "/v1/machines#x"} {
		if _, err := call(t.Context(), "personal", mcpcatalog.Request{Method: "POST", Path: path}); err == nil || seen != nil {
			t.Errorf("%s was replayed", path)
		}
	}
}
