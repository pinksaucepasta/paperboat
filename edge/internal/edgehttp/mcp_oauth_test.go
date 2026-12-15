package edgehttp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type mcpAuthorityTest struct {
	browserAuthorityTest
	host     string
	lookups  atomic.Int32
	mu       sync.Mutex
	requests []control.BrowserAuthorizeRequest
}

func (a *mcpAuthorityTest) MCPMetadata(_ context.Context, host string) (control.MCPMetadata, error) {
	a.lookups.Add(1)
	if host != a.host {
		return control.MCPMetadata{}, control.ErrBrowserDenied
	}
	return control.MCPMetadata{AuthorizationServer: "https://auth.example.test", Path: "/mcp", Resource: "https://" + host + "/mcp"}, nil
}

func (a *mcpAuthorityTest) Authorize(ctx context.Context, in control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	a.mu.Lock()
	a.requests = append(a.requests, in)
	a.mu.Unlock()
	return a.browserAuthorityTest.Authorize(ctx, in)
}

func TestMCPHostServesProtectedResourceMetadataAndChallenges(t *testing.T) {
	m, d := browserTestMatch()
	a := &mcpAuthorityTest{browserAuthorityTest: browserAuthorityTest{decision: d}, host: m.Host}
	b := BrowserAccess{Authority: a}

	w := httptest.NewRecorder()
	_, finish, ok := b.authorize(w, httptest.NewRequest("GET", "https://"+m.Host+mcpMetadataPath+"/mcp", nil), m)
	finish()
	var meta struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if ok || w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &meta) != nil || meta.Resource != "https://"+m.Host+"/mcp" ||
		len(meta.AuthorizationServers) != 1 || meta.AuthorizationServers[0] != "https://auth.example.test" {
		t.Fatalf("metadata status=%d body=%s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	_, finish, ok = b.authorize(w, httptest.NewRequest("POST", "https://"+m.Host+"/mcp", strings.NewReader("{}")), m)
	finish()
	want := `Bearer resource_metadata="https://` + m.Host + mcpMetadataPath + `/mcp"`
	if ok || w.Code != 401 || w.Header().Get("WWW-Authenticate") != want {
		t.Fatalf("no token: status=%d challenge=%q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	if a.lookups.Load() != 1 {
		t.Fatalf("metadata looked up %d times, want 1 (cached)", a.lookups.Load())
	}

	a.failure = control.ErrBrowserUnauthenticated // wrong audience, expired or revoked token
	r := httptest.NewRequest("POST", "https://"+m.Host+"/mcp", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer wrong-audience")
	w = httptest.NewRecorder()
	_, finish, ok = b.authorize(w, r, m)
	finish()
	if ok || w.Code != 401 || !strings.Contains(w.Header().Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("refused token: status=%d challenge=%q", w.Code, w.Header().Get("WWW-Authenticate"))
	}

	a.failure = control.ErrBrowserDenied // a valid token of someone the server does not admit
	w = httptest.NewRecorder()
	_, finish, ok = b.authorize(w, r, m)
	finish()
	if ok || w.Code != 403 {
		t.Fatalf("denied token: status=%d", w.Code)
	}
}

func TestMCPBearerIsCheckedByControlAndNeverForwarded(t *testing.T) {
	m, d := browserTestMatch()
	a := &mcpAuthorityTest{browserAuthorityTest: browserAuthorityTest{decision: d}, host: m.Host}
	b := BrowserAccess{Authority: a}
	r := httptest.NewRequest("POST", "https://"+m.Host+"/mcp", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer agent-token")
	r.Header.Set("Origin", "https://elsewhere.example.test") // agents are not browsers: no same-origin rule
	w := httptest.NewRecorder()
	allowed, finish, ok := b.authorize(w, r, m)
	defer finish()
	if !ok {
		t.Fatalf("authorize status=%d", w.Code)
	}
	if allowed.Header.Get("Authorization") != "" {
		t.Fatal("the OAuth token was forwarded to the machine")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.requests) == 0 || a.requests[0].CredentialKind != "mcp_oauth" || a.requests[0].Token != "agent-token" {
		t.Fatalf("control asked with %+v", a.requests)
	}
}

func TestNonMCPHostIgnoresBearerTokens(t *testing.T) {
	m, d := browserTestMatch()
	a := &mcpAuthorityTest{browserAuthorityTest: browserAuthorityTest{decision: d}, host: "other.example.test"}
	b := BrowserAccess{Authority: a}
	r := httptest.NewRequest("POST", "https://"+m.Host+"/api", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer app-token")
	w := httptest.NewRecorder()
	_, finish, ok := b.authorize(w, r, m)
	finish()
	if ok || w.Code != http.StatusNotFound {
		t.Fatalf("status=%d", w.Code)
	}
	if len(a.requests) != 0 {
		t.Fatal("an application's own bearer token was sent to control")
	}
}
