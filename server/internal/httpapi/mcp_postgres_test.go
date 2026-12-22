package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth/mcpauthtest"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

type recordingRevoker struct {
	mu    sync.Mutex
	calls []string
}

func (r *recordingRevoker) RevokeWorkOSAuthorizedApplication(_ context.Context, subject, clientID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, subject+" "+clientID)
	return nil
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// The hosted MCP endpoint end to end on PostgreSQL: an AuthKit token signs in, the hosted tools list and one runs
// against the real routes; the MCP token works on /v1/mcp only, a CLI token does not work there, a suspended account
// and an expired authorization are refused, and the expired authorization is revoked at WorkOS once.
func TestHostedMCPEndToEndOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	user, subject, machine := "mcp_user_"+suffix, "user_workos_"+suffix, "mcp_machine_"+suffix
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$2,$1||'@example.test','active')`, user, subject)
	exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machine, user)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,installation_generation) VALUES($1,$2,$1,'mcp-host','linux','amd64','/workspace','online','occupied',1)`, machine, user)
	// A CLI session of the same account, with the access token hashed as DeviceService hashes it.
	const sessionKey = "test-mcp-session-key"
	cliToken := "cli-token-" + suffix
	mac := hmac.New(sha256.New, []byte(sessionKey))
	mac.Write([]byte(cliToken))
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat','mcp test','desktop','linux',ARRAY['machines:read'],'active',now(),now())`, "mcp-cli-"+suffix, user)
	exec(`INSERT INTO cli_access_tokens(token_hash,cli_client_session_id,expires_at,created_at) VALUES($1,$2,now()+interval '1 hour',now())`, hex.EncodeToString(mac.Sum(nil)), "mcp-cli-"+suffix)

	issuer := mcpauthtest.New(t)
	cfg := config.Default()
	cfg.HTTP.PublicBaseURL = "https://api.example.test"
	cfg.MCP.AuthorizationServer = issuer.URL
	resource := MCPResource(cfg)
	writer := audit.NewWriter(store)
	revoker := &recordingRevoker{}
	authorizer := &mcpauth.Authorizer{DB: store, Audit: writer, Revoker: revoker, MaxAge: cfg.MCP.MaxAuthorizationAge}
	handler := NewRouter(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:       auth.NewService(store, writer, nil, []string{"test-mcp-key"}, false),
		DeviceAuth: auth.NewDeviceService(store, writer, cfg.CLIAuth, []string{sessionKey}),
		Workspaces: workspace.New(store), Machines: usermachines.New(store, writer, usermachines.Policy{}, nil),
		MCPVerifier: mcpauth.NewVerifier(issuer.URL, resource, nil), MCPAuthorizer: authorizer})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	mcpToken := issuer.Token(t, issuer.Claims(subject, resource))

	// Sign in with the SDK's own client, list the hosted tools and run machine_list.
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: server.URL + mcpPath, HTTPClient: &http.Client{Transport: bearerTransport{mcpToken}}, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for _, tool := range listed.Tools {
		got = append(got, tool.Name)
	}
	catalog, _ := mcpcatalog.Tools()
	for _, tool := range catalog {
		if !tool.LocalOnly {
			want = append(want, tool.Name)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("hosted tools = %v, want the catalog's non-local tools %v", got, want)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "machine_list", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var machines struct {
		Machines []map[string]any `json:"machines"`
		Total    int              `json:"total"`
	}
	if result.IsError || json.Unmarshal([]byte(text), &machines) != nil || machines.Total != 1 || len(machines.Machines) != 1 || machines.Machines[0]["alias"] != "mcp-host" {
		t.Fatalf("machine_list = %v %s", result.IsError, text)
	}
	if result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "machine_list", Arguments: map[string]any{"bogus": true}}); err != nil || !result.IsError {
		t.Fatalf("machine_list with an unknown argument = %v %v", result, err)
	}
	var connected int
	if err := store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM audit_events WHERE actor_user_id=$1 AND event_type='mcp.authorization.connected'`, user).Scan(&connected); err != nil || connected != 1 {
		t.Fatalf("connected audit events = %d, %v", connected, err)
	}

	raw := func(method, path, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader(mcpListToolsBody)
		}
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := raw(http.MethodPost, mcpPath, mcpToken); rec.Code != http.StatusOK {
		t.Fatalf("MCP token on /v1/mcp = %d %s", rec.Code, rec.Body.String())
	}
	if rec := raw(http.MethodGet, "/v1/machines", mcpToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("MCP token on /v1/machines = %d, want 401", rec.Code)
	}
	if rec := raw(http.MethodGet, "/v1/machines", cliToken); rec.Code != http.StatusOK {
		t.Fatalf("CLI token on /v1/machines = %d %s (the fixture must be a working CLI token)", rec.Code, rec.Body.String())
	}
	if rec := raw(http.MethodPost, mcpPath, cliToken); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Header().Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("CLI token on /v1/mcp = %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	wrongAudience := issuer.Claims(subject, resource)
	wrongAudience["aud"] = "https://api.example.test/v1/other"
	if rec := raw(http.MethodPost, mcpPath, issuer.Token(t, wrongAudience)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("token for another audience = %d", rec.Code)
	}
	stranger := issuer.Claims("user_workos_unknown_"+suffix, resource)
	if rec := raw(http.MethodPost, mcpPath, issuer.Token(t, stranger)); rec.Code != http.StatusForbidden {
		t.Fatalf("token of a WorkOS user with no Paperboat account = %d", rec.Code)
	}

	// A suspended account is refused on its next request, with the same token.
	exec(`UPDATE users SET status='suspended' WHERE id=$1`, user)
	if rec := raw(http.MethodPost, mcpPath, mcpToken); rec.Code != http.StatusForbidden {
		t.Fatalf("suspended account = %d %s", rec.Code, rec.Body.String())
	}
	exec(`UPDATE users SET status='active' WHERE id=$1`, user)

	// An authorization older than the maximum age ends: refused, and revoked at WorkOS exactly once.
	claims := issuer.Claims(subject, resource)
	exec(`UPDATE paperboat.mcp_authorizations SET created_at=now()-$2::interval WHERE consent_id=$1`, claims["sid"], fmt.Sprintf("%d seconds", int(cfg.MCP.MaxAuthorizationAge.Seconds())+60))
	for range 2 {
		if rec := raw(http.MethodPost, mcpPath, mcpToken); rec.Code != http.StatusUnauthorized {
			t.Fatalf("expired authorization = %d %s", rec.Code, rec.Body.String())
		}
	}
	if !slices.Equal(revoker.calls, []string{subject + " " + claims["client_id"].(string)}) {
		t.Fatalf("WorkOS revocations = %v", revoker.calls)
	}
	var revoked, workOSRevoked bool
	if err := store.SQL().QueryRowContext(t.Context(), `SELECT revoked_at IS NOT NULL, workos_revoked_at IS NOT NULL FROM paperboat.mcp_authorizations WHERE consent_id=$1`, claims["sid"]).Scan(&revoked, &workOSRevoked); err != nil || !revoked || !workOSRevoked {
		t.Fatalf("expired authorization row: revoked %v, WorkOS revoked %v, %v", revoked, workOSRevoked, err)
	}
	// A new consent of the same account and client (the client signed in again) works.
	fresh := issuer.Claims(subject, resource)
	fresh["sid"] = "app_consent_fresh_" + suffix
	if rec := raw(http.MethodPost, mcpPath, issuer.Token(t, fresh)); rec.Code != http.StatusOK {
		t.Fatalf("new authorization after expiry = %d %s", rec.Code, rec.Body.String())
	}
	// Another account cannot reuse a consent ID that belongs to this one.
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$2,$1||'@example.test','active')`, user+"_b", subject+"_b")
	stolen := issuer.Claims(subject+"_b", resource)
	stolen["sid"] = fresh["sid"]
	if rec := raw(http.MethodPost, mcpPath, issuer.Token(t, stolen)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("consent of another account = %d", rec.Code)
	}
}
