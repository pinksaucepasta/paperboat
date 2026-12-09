package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

type fakeScopeAPI struct {
	scopeStatus   int
	scopeBody     string
	scopeError    string
	visibleBody   string
	installations string
	lastRequest   map[string]any
	basicOK       bool
	visibleBearer string
}

func (f *fakeScopeAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/applications/Iv1.client/token/scoped":
			user, pass, ok := r.BasicAuth()
			f.basicOK = ok && user == "Iv1.client" && pass == "client-secret"
			f.lastRequest = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&f.lastRequest)
			if f.scopeStatus != 0 {
				w.WriteHeader(f.scopeStatus)
				_, _ = w.Write([]byte(f.scopeError))
				return
			}
			_, _ = w.Write([]byte(f.scopeBody))
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations/repositories":
			// Not a GitHub endpoint: GitHub routes it to /user/installations/{installation_id} and answers 404.
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations":
			body := f.installations
			if body == "" {
				body = `{"total_count":2,"installations":[{"id":5,"account":{"login":"someone-else"}},{"id":77,"account":{"login":"Octo"}}]}`
			}
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations/77/repositories":
			f.visibleBearer = r.Header.Get("Authorization")
			body := f.visibleBody
			if body == "" {
				body = `{"total_count":1,"repositories":[{"id":4242}]}`
			}
			_, _ = w.Write([]byte(body))
		default:
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	})
}

func scopedBody(permission string) string {
	return fmt.Sprintf(`{"token":"ghu_scoped","installation":{"repository_selection":"selected","permissions":{"contents":%q,"metadata":"read"}}}`, permission)
}

func newTestScoper(t *testing.T, api *fakeScopeAPI) HTTPScopedTokens {
	t.Helper()
	server := httptest.NewServer(api.handler())
	t.Cleanup(server.Close)
	return HTTPScopedTokens{BaseURL: server.URL, ClientID: "Iv1.client", ClientSecret: "client-secret", Client: server.Client()}
}

func TestScopedTokenRequestCarriesExactlyOneRepositoryAndContentsPermission(t *testing.T) {
	for _, permission := range []string{"read", "write"} {
		api := &fakeScopeAPI{scopeBody: scopedBody(permission)}
		token, expires, err := newTestScoper(t, api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", 4242, permission)
		if err != nil || token != "ghu_scoped" || expires.IsZero() {
			t.Fatalf("%s: token=%q err=%v", permission, token, err)
		}
		encoded, _ := json.Marshal(api.lastRequest)
		if want := fmt.Sprintf(`{"access_token":"ghu_user","permissions":{"contents":%q},"repository_ids":[4242],"target":"octo"}`, permission); string(encoded) != want {
			t.Fatalf("%s: request = %s, want %s", permission, encoded, want)
		}
		if !api.basicOK || api.visibleBearer != "Bearer ghu_scoped" {
			t.Fatalf("%s: basic auth=%t visibility check bearer=%q", permission, api.basicOK, api.visibleBearer)
		}
	}
}

func TestScopedTokenBroaderThanAskedIsRefused(t *testing.T) {
	cases := map[string]*fakeScopeAPI{
		"write when read asked": {scopeBody: scopedBody("write")},
		"extra permission":      {scopeBody: `{"token":"t","installation":{"repository_selection":"selected","permissions":{"contents":"read","administration":"write"}}}`},
		"all repositories":      {scopeBody: `{"token":"t","installation":{"repository_selection":"all","permissions":{"contents":"read"}}}`},
		"reaches two repos":     {scopeBody: scopedBody("read"), visibleBody: `{"total_count":2,"repositories":[{"id":4242},{"id":1}]}`},
		"reaches other repo":    {scopeBody: scopedBody("read"), visibleBody: `{"total_count":1,"repositories":[{"id":9}]}`},
		"echoes the user token": {scopeBody: `{"token":"ghu_user","installation":{"repository_selection":"selected","permissions":{"contents":"read"}}}`},
	}
	for name, api := range cases {
		if token, _, err := newTestScoper(t, api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", 4242, "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) || token != "" {
			t.Fatalf("%s: token=%q err=%v, want refusal", name, token, err)
		}
	}
}

// G-34/P-09: the check called GET /user/installations/repositories, which GitHub answers 404, so every issuance failed
// as "repository not found". The token is checked through the target account's installation instead.
func TestScopedTokenCheckUsesTheTargetInstallation(t *testing.T) {
	api := &fakeScopeAPI{scopeBody: scopedBody("read")}
	if token, _, err := newTestScoper(t, api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", 4242, "read"); err != nil || token != "ghu_scoped" {
		t.Fatalf("token=%q err=%v", token, err)
	}
	for name, installations := range map[string]string{
		"no installation on the owner": `{"total_count":1,"installations":[{"id":5,"account":{"login":"someone-else"}}]}`,
		"two installations on it":      `{"total_count":2,"installations":[{"id":77,"account":{"login":"octo"}},{"id":78,"account":{"login":"octo"}}]}`,
	} {
		token, _, err := newTestScoper(t, &fakeScopeAPI{scopeBody: scopedBody("read"), installations: installations}).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", 4242, "read")
		if !errors.Is(err, ErrRepositoryAccessUnavailable) || token != "" {
			t.Fatalf("%s: token=%q err=%v", name, token, err)
		}
	}
}

func TestScopedTokenRevocationAndOutageFail(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusUnauthorized:        ErrRepoNotFound, // authorization revoked
		http.StatusNotFound:            ErrRepoNotFound, // installation removed
		http.StatusUnprocessableEntity: ErrRepoNotFound, // repository no longer covered by the App
		http.StatusForbidden:           ErrRepoNotFound, // installation suspended
		http.StatusBadGateway:          ErrRepositoryAccessUnavailable,
	} {
		token, _, err := newTestScoper(t, &fakeScopeAPI{scopeStatus: status}).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", 4242, "read")
		if !errors.Is(err, want) || token != "" {
			t.Fatalf("status %d: token=%q err=%v, want %v", status, token, err, want)
		}
	}
	// Without the client credentials there is no request and no token.
	if _, _, err := (HTTPScopedTokens{}).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", 4242, "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) {
		t.Fatalf("unconfigured err = %v", err)
	}
}

// The 503 that reached a recipe machine named nothing; the error now carries GitHub's status and short message
// (and never the user token), so a support reference tells an outage from a rate limit from a scope problem.
func TestScopedTokenErrorsNameGitHubsStatusAndMessage(t *testing.T) {
	for _, test := range []struct {
		api  *fakeScopeAPI
		want string
	}{
		{&fakeScopeAPI{scopeStatus: http.StatusBadGateway, scopeError: `{"message":"Server Error"}`}, "github status 502: Server Error"},
		{&fakeScopeAPI{scopeStatus: http.StatusForbidden, scopeError: `{"message":"Resource not accessible by integration"}`}, "github status 403: Resource not accessible by integration"},
		{&fakeScopeAPI{scopeBody: scopedBody("read"), visibleBody: `{"total_count":2,"repositories":[{"id":4242},{"id":1}]}`}, "sees 2 repositories"},
	} {
		_, _, err := newTestScoper(t, test.api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", 4242, "read")
		if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "ghu_user") {
			t.Fatalf("err = %v, want it to contain %q and no token", err, test.want)
		}
	}
}

type fixedScoper struct {
	token string
	err   error
	calls []string
}

func (m *fixedScoper) ScopeRepositoryToken(_ context.Context, userToken, owner string, id int64, permission string) (string, time.Time, error) {
	m.calls = append(m.calls, fmt.Sprintf("%s/%s/%d/%s", userToken, owner, id, permission))
	return m.token, time.Now().Add(time.Hour), m.err
}

func TestIssueUserRepositoryAccessWithoutScoperRefuses(t *testing.T) {
	service := NewService(nil, nil, &FakeClient{}, config.Config{})
	if _, err := service.IssueUserRepositoryAccess(context.Background(), "usr", "4242", "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) {
		t.Fatalf("err = %v, want ErrRepositoryAccessUnavailable (user token must never be leased)", err)
	}
}

// TestIssueUserRepositoryAccessNeverReturnsUserToken: a machine gets the token
// narrowed to that repository, never the stored user token, and a failed
// narrowing is refused rather than answered with the full token.
func TestIssueUserRepositoryAccessNeverReturnsUserToken(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run Postgres integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	userID := "usr_gh_scoped_" + suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id, workos_subject, primary_email, status) VALUES ($1, $2, $3, 'active')`,
		userID, "workos_gh_scoped_"+suffix, "gh-scoped-"+suffix+"@example.com"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{}
	cfg.Secrets.EncryptionKey = "scoped-token-test-encryption-key"
	cfg.GitHub.AppID = "12345"
	ciphertext, err := secrets.Encrypt(cfg.Secrets.EncryptionKey, "ghu_user_token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.github_oauth_tokens (user_id, token_ciphertext, scopes, provider_account_login, last_validated_at, created_at, updated_at)
		 VALUES ($1, $2, ARRAY[]::text[], 'octo', now(), now(), now())`, userID, ciphertext); err != nil {
		t.Fatal(err)
	}
	client := &FakeClient{Repos: map[string]Repo{"config": {ID: "4242", Owner: "octo", Name: "config", DefaultBranch: "main", CloneURL: "https://github.com/octo/config.git", Private: true}}}
	service := NewService(store, audit.NewWriter(store), client, cfg)
	scoper := &fixedScoper{token: "ghu_scoped"}
	service.SetRepositoryTokenScoper(scoper)
	for _, permission := range []string{"read", "write"} {
		access, err := service.IssueUserRepositoryAccess(ctx, userID, "4242", permission)
		if err != nil || access.Token != "ghu_scoped" || access.ExpiresAt.After(time.Now().Add(16*time.Minute)) {
			t.Fatalf("%s: access = %q %v, %v", permission, access.Token, access.ExpiresAt, err)
		}
	}
	if len(scoper.calls) != 2 || scoper.calls[0] != "ghu_user_token/octo/4242/read" || scoper.calls[1] != "ghu_user_token/octo/4242/write" {
		t.Fatalf("scope calls = %v", scoper.calls)
	}
	// Narrowing fails: refused, no fallback to the full token.
	service.SetRepositoryTokenScoper(&fixedScoper{err: ErrRepositoryAccessUnavailable})
	if access, err := service.IssueUserRepositoryAccess(ctx, userID, "4242", "read"); err == nil || access.Token != "" {
		t.Fatalf("failed narrowing: access=%q err=%v", access.Token, err)
	}
	// A scoper echoing the user token is refused.
	service.SetRepositoryTokenScoper(&fixedScoper{token: "ghu_user_token"})
	if access, err := service.IssueUserRepositoryAccess(ctx, userID, "4242", "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) || access.Token != "" {
		t.Fatalf("echoed user token: access=%q err=%v", access.Token, err)
	}
	// The repository is no longer visible to the owner: refused before narrowing.
	service.SetRepositoryTokenScoper(scoper)
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, "999", "read"); !errors.Is(err, ErrRepoNotFound) || len(scoper.calls) != 2 {
		t.Fatalf("hidden repo err = %v calls=%v", err, scoper.calls)
	}
	// P-09: that answer is final (reconnect or pick another repository); a failed narrowing is not.
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, "999", "read"); !errors.Is(err, ErrRepositoryUnreachable) {
		t.Fatalf("hidden repo err = %v, want ErrRepositoryUnreachable", err)
	}
	service.SetRepositoryTokenScoper(&fixedScoper{err: fmt.Errorf("%w: github status 403: rate limited", ErrRepoNotFound)})
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, "4242", "read"); err == nil || errors.Is(err, ErrRepositoryUnreachable) {
		t.Fatalf("narrowing failure err = %v, want a retryable error", err)
	}
}

// The zero-value scoper must not fall back to http.DefaultClient (no timeout): tools/verify-source-policy.sh default-http.
func TestScopedTokensZeroClientIsBounded(t *testing.T) {
	c := (HTTPScopedTokens{}).httpClient()
	if c == http.DefaultClient || c.Timeout <= 0 {
		t.Fatalf("zero-value client = %+v, want a client with a timeout", c)
	}
}
