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

// Every catalog tool that is not local-only is served here with exactly the catalog's input properties, and
// nothing else is: the hosted and local servers offer the same tool shapes.
func TestHostedMCPToolsMatchTheCatalog(t *testing.T) {
	tools, err := mcpcatalog.Tools()
	if err != nil {
		t.Fatal(err)
	}
	hosted := map[string]bool{}
	for _, tool := range tools {
		if tool.LocalOnly {
			continue
		}
		hosted[tool.Name] = true
		impl, ok := hostedMCPTools[tool.Name]
		if !ok {
			t.Errorf("catalog tool %s is not local-only but has no hosted implementation", tool.Name)
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		var want []string
		for name := range schema.Properties {
			want = append(want, name)
		}
		got := slices.Clone(impl.properties)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s reads %v, the catalog declares %v", tool.Name, got, want)
		}
		// A hosted tool above the read tier needs a grantable toolset whose scope the replayed routes demand.
		if _, ok := mcpToolsetScopes[tool.Toolset]; tool.Tier() != mcpcatalog.TierRead && !ok {
			t.Errorf("hosted write tool %s is in toolset %q, which has no scope in mcpToolsetScopes", tool.Name, tool.Toolset)
		}
	}
	for name := range hostedMCPTools {
		if !hosted[name] {
			t.Errorf("hosted tool %s is missing from the catalog or marked local-only", name)
		}
	}
}
