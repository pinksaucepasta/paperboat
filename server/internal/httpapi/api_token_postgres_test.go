package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/favorites"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestAPITokenBearerRequests(t *testing.T) {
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
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, member, team := "apit_owner_"+suffix, "apit_member_"+suffix, "apit-"+suffix
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active'),($2,$2,$2||'@example.test','active')`, owner, member)
	exec(`INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, member)
	writer := audit.NewWriter(store)
	tokens := apitokens.New(store, writer, config.Default().APITokens, "test-encryption-key-0123456789abcdef")
	teamScope := workspace.Scope{ID: team, TeamID: team}
	ownerToken, ownerSecret, err := tokens.Create(t.Context(), owner, teamScope, apitokens.CreateInput{Name: "owner"}, "")
	if err != nil {
		t.Fatal(err)
	}
	memberToken, secret, err := tokens.Create(t.Context(), member, teamScope, apitokens.CreateInput{Name: "ci", Scope: json.RawMessage(`[{"dst":["machine:*"],"allow":["exec"]}]`)}, "")
	if err != nil {
		t.Fatal(err)
	}
	handler := NewRouter(Options{Config: config.Default(), Auth: auth.NewService(store, writer, nil, []string{"test-api-token-key"}, false),
		DeviceAuth: auth.NewDeviceService(store, writer, config.Default().CLIAuth, []string{"test-api-token-session-key"}),
		Workspaces: workspace.New(store), APITokens: tokens, Favorites: favorites.NewService(store), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	// Regions and their servers are console-only: a valid API token is refused before the handler runs, on every one of their routes.
	regionsOnly := NewRouter(Options{Config: config.Default(), Auth: auth.NewService(store, writer, nil, []string{"test-api-token-key"}, false),
		DeviceAuth: auth.NewDeviceService(store, writer, config.Default().CLIAuth, []string{"test-api-token-session-key"}),
		Workspaces: workspace.New(store), APITokens: tokens, Selfhost: &SelfhostHandlers{Service: selfhost.New(store, strings.Repeat("k", 32))}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	for _, route := range [][2]string{{"GET", "/v1/selfhost/regions"}, {"POST", "/v1/selfhost/regions"}, {"PATCH", "/v1/selfhost/regions/lab"}, {"DELETE", "/v1/selfhost/regions/lab"},
		{"GET", "/v1/selfhost/servers"}, {"PATCH", "/v1/selfhost/servers/srv_1"}, {"DELETE", "/v1/selfhost/servers/srv_1"}, {"POST", "/v1/selfhost/joins"}, {"GET", "/v1/selfhost/joins/join_1"}} {
		req := httptest.NewRequest(route[0], route[1], strings.NewReader(`{"name":"x"}`))
		req.Header.Set("Authorization", "Bearer "+ownerSecret)
		rec := httptest.NewRecorder()
		regionsOnly.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s with an API token = %d %s", route[0], route[1], rec.Code, rec.Body.String())
		}
	}
	lastRetryAfter := ""
	do := func(method, path, bearer, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		lastRetryAfter = rec.Header().Get("Retry-After")
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		// Successful responses use the server's data envelope, as every client expects.
		if rec.Code < 300 {
			raw, ok := out["data"]
			if !ok {
				t.Fatalf("%s %s: response is not in the data envelope: %s", method, path, rec.Body.String())
			}
			if data, isObject := raw.(map[string]any); isObject {
				return rec.Code, data
			}
			return rec.Code, map[string]any{"data": raw}
		}
		return rec.Code, out
	}
	code := func(out map[string]any) string {
		e, _ := out["error"].(map[string]any)
		s, _ := e["code"].(string)
		return s
	}

	status, out := do(http.MethodGet, "/v1/workspaces/"+team+"/api-tokens", secret, "")
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	list, _ := out["api_tokens"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["id"] != memberToken.ID || list[0].(map[string]any)["created_by"] != "user:"+member+"@example.test" || list[0].(map[string]any)["scope"] == nil {
		t.Fatalf("member sees %v", list)
	}
	if out["active_total"] != float64(1) || out["ended_total"] != float64(0) {
		t.Fatalf("totals %v %v", out["active_total"], out["ended_total"])
	}
	for q, want := range map[string]int{"CI": 1, "owner": 0} {
		if status, out = do(http.MethodGet, "/v1/workspaces/"+team+"/api-tokens?q="+q, secret, ""); status != http.StatusOK || len(out["api_tokens"].([]any)) != want || out["active_total"] != float64(want) {
			t.Fatalf("q=%s = %d %v, want %d", q, status, out, want)
		}
	}
	if status, out = do(http.MethodGet, "/v1/workspaces/"+team+"/api-tokens?state=ended", secret, ""); status != http.StatusOK || len(out["api_tokens"].([]any)) != 0 {
		t.Fatalf("ended list = %d %v", status, out)
	}
	if status, out = do(http.MethodGet, "/v1/workspaces/"+team+"/api-tokens?state=bogus", secret, ""); status != http.StatusBadRequest {
		t.Fatalf("bogus state = %d %v", status, out)
	}
	if status, out = do(http.MethodGet, "/v1/workspaces/personal/api-tokens", secret, ""); status != http.StatusForbidden || code(out) != "workspace_unavailable" {
		t.Fatalf("other workspace path = %d %v", status, out)
	}
	if status, out = do(http.MethodGet, "/v1/favorites?workspace=personal", secret, ""); status != http.StatusForbidden || code(out) != "workspace_unavailable" {
		t.Fatalf("other workspace selector = %d %v", status, out)
	}
	if status, out = do(http.MethodGet, "/v1/favorites", ownerSecret, ""); status != http.StatusOK {
		t.Fatalf("an unscoped token acts as its creator in its workspace = %d %v", status, out)
	}
	// This token has a scope: it reads and changes only what its scope is checked on; anything
	// else is refused rather than widened.
	if status, out = do(http.MethodGet, "/v1/favorites", secret, ""); status != http.StatusForbidden || code(out) != "outside_token_scope" {
		t.Fatalf("scoped token read = %d %v", status, out)
	}
	if status, out = do(http.MethodPut, "/v1/favorites", secret, `{}`); status != http.StatusForbidden || code(out) != "outside_token_scope" {
		t.Fatalf("scoped token change outside its scope = %d %v", status, out)
	}
	// pb signs in with a token: the exchange returns a CLI session of the creator that carries it.
	session := func(bearer string) string {
		t.Helper()
		status, out := do(http.MethodPost, "/v1/auth/api-token-sessions", bearer, `{"client_label":"ci runner","device_type":"server","os":"linux"}`)
		access, _ := out["access_token"].(string)
		if status != http.StatusOK || access == "" || out["refresh_token"] == "" {
			t.Fatalf("api token session = %d %v", status, out)
		}
		return access
	}
	scopedSession := session(secret)
	if status, out = do(http.MethodGet, "/v1/favorites", scopedSession, ""); status != http.StatusForbidden || code(out) != "outside_token_scope" {
		t.Fatalf("a scoped token's session reads outside its scope = %d %v", status, out)
	}
	if status, out = do(http.MethodGet, "/v1/workspaces", scopedSession, ""); status != http.StatusOK {
		t.Fatalf("a scoped token's session = %d %v", status, out)
	}
	if status, out = do(http.MethodPut, "/v1/favorites", scopedSession, `{}`); status != http.StatusForbidden || code(out) != "outside_token_scope" {
		t.Fatalf("a scoped token's session changes outside its scope = %d %v", status, out)
	}
	ownerSession := session(ownerSecret)
	if status, out = do(http.MethodGet, "/v1/favorites", ownerSession, ""); status != http.StatusOK {
		t.Fatalf("an unscoped token's session = %d %v", status, out)
	}
	if status, out = do(http.MethodPost, "/v1/auth/api-token-sessions", ownerSession, `{"client_label":"x","device_type":"server","os":"linux"}`); status != http.StatusUnauthorized || code(out) != "api_token_required" {
		t.Fatalf("a session cannot start another session = %d %v", status, out)
	}
	// SDK throttling reaches the real authenticated HTTP boundary with a typed retry response.
	rates := config.Default().RateLimits
	rates.SDKSessionPerMinute, rates.SDKSessionBurst = 1, 1
	planlimits.ConfigureSDKRates(rates)
	t.Cleanup(func() { planlimits.ConfigureSDKRates(config.Default().RateLimits) })
	_ = session(ownerSecret)
	status, out = do(http.MethodPost, "/v1/auth/api-token-sessions", ownerSecret, `{"client_label":"sdk limited","device_type":"container","os":"linux"}`)
	if status != http.StatusTooManyRequests || code(out) != "sdk_limit_reached" || lastRetryAfter == "" {
		t.Fatalf("SDK session throttle: status=%d code=%s retry-after=%s", status, code(out), lastRetryAfter)
	}
	planlimits.ConfigureSDKRates(config.Default().RateLimits)
	// No token, nor a session made from one, can mint a token: it could be wider or outlive it.
	for _, c := range []struct{ name, bearer, code string }{
		{"scoped token", secret, "outside_token_scope"},
		{"scoped token's session", scopedSession, "outside_token_scope"},
		{"unscoped token", ownerSecret, "forbidden"},
		{"unscoped token's session", ownerSession, "forbidden"},
	} {
		if status, out = do(http.MethodPost, "/v1/workspaces/"+team+"/api-tokens", c.bearer, `{"name":"more"}`); status != http.StatusForbidden || code(out) != c.code {
			t.Fatalf("%s creates a token = %d %v", c.name, status, out)
		}
	}
	if status, out = do(http.MethodDelete, "/v1/workspaces/"+team+"/api-tokens/"+ownerToken.ID, secret, ""); status != http.StatusNotFound {
		t.Fatalf("member revokes owner's token = %d %v", status, out)
	}
	if status, out = do(http.MethodDelete, "/v1/workspaces/"+team+"/api-tokens/"+memberToken.ID, secret, ""); status != http.StatusOK || out["api_token"].(map[string]any)["revoked_at"] == nil {
		t.Fatalf("revoke own = %d %v", status, out)
	}
	if status, out = do(http.MethodGet, "/v1/workspaces", scopedSession, ""); status != http.StatusUnauthorized {
		t.Fatalf("the session ends with its token = %d %v", status, out)
	}
	var metadata []byte
	if err := store.SQL().QueryRowContext(t.Context(), `SELECT metadata FROM audit_events WHERE resource_id=$1 AND event_type='api_token.revoked'`, memberToken.ID).Scan(&metadata); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(metadata), `"api_token_id": "`+memberToken.ID+`"`) && !strings.Contains(string(metadata), `"api_token_id":"`+memberToken.ID+`"`) {
		t.Fatalf("audit metadata %s does not name the token", metadata)
	}
	if status, out = do(http.MethodGet, "/v1/favorites", secret, ""); status != http.StatusUnauthorized || code(out) != "api_token_invalid" {
		t.Fatalf("revoked = %d %v", status, out)
	}
	if status, out = do(http.MethodGet, "/v1/favorites", "pbat_garbage", ""); status != http.StatusUnauthorized || code(out) != "api_token_invalid" {
		t.Fatalf("malformed = %d %v", status, out)
	}
	// F21-14: failed authentications are limited per client network (burst 10, the two above
	// included); then the network is refused before the database is asked.
	failures := 2
	for ; failures < 30; failures++ {
		if status, out = do(http.MethodGet, "/v1/favorites", "pbat_garbage", ""); status == http.StatusTooManyRequests {
			break
		}
	}
	if code(out) != "rate_limited" || failures != 10 {
		t.Fatalf("token failures limited after %d: %d %v", failures, status, out)
	}
}

func TestAPITokenCreateValidationErrors(t *testing.T) {
	// The handler maps service errors without a database; the request fails before storage.
	tokens := apitokens.New(nil, nil, config.Default().APITokens, "")
	for body, want := range map[string]string{
		`{"name":"Bad Name"}`:                 "validation_failed",
		`{"name":"ok","expires_in_days":0}`:   "validation_failed",
		`{"name":"ok","expires_in_days":366}`: "validation_failed",
		`{"name":"ok","scope":[]}`:            "invalid_api_token_scope",
		`{"name":"ok","unknown":1}`:           "validation_failed",
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/workspaces/personal/api-tokens", strings.NewReader(body))
		req.SetPathValue("ws", "personal")
		req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, principal{User: auth.User{ID: "user_1"}}))
		rec := httptest.NewRecorder()
		apiTokenCreate(tokens).ServeHTTP(rec, req)
		var out ErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Error.Code != want {
			t.Fatalf("%s: %d %s, want %s", body, rec.Code, rec.Body, want)
		}
		if want == "invalid_api_token_scope" && (rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"errors"`)) {
			t.Fatalf("scope error: %d %s", rec.Code, rec.Body)
		}
	}
}
