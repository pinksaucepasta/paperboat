package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
	"github.com/pinksaucepasta/paperboat/server/internal/testauth"
)

// tokenWriteClient answers whether an access token may write, as the real client does.
type tokenWriteClient struct {
	*pbgithub.FakeClient
	writes bool
}

func (c *tokenWriteClient) TokenMayWrite(context.Context, string, string, string) (bool, error) {
	return c.writes, nil
}

// A server without a GitHub app: the console's routes for an access token, for itself, for a waiting pb and for a team.
func TestGitHubAccessTokenRoute(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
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
	cfg := config.Default()
	cfg.HTTP.PublicBaseURL = "https://api.example.test"
	cfg.HTTP.BrowserLoginOrigin = "https://login.example.test"
	cfg.Secrets.EncryptionKey = "github-token-route-encryption-key"
	cfg.RateLimits.SignInPerMinute, cfg.RateLimits.SignInBurst = 1000, 1000
	writer := audit.NewWriter(store)
	accounts := auth.NewService(store, writer, testauth.FakeSignInVerifier{}, []string{"github-token-session"}, true, "https://login.example.test")
	devices := auth.NewDeviceService(store, writer, cfg.CLIAuth, []string{"github-token-machine"})
	devices.ConfigureAuthorizationEncryptionKey("test-device-recovery-key")
	number := time.Now().UnixNano()
	fake := &tokenWriteClient{FakeClient: &pbgithub.FakeClient{User: pbgithub.GitHubUser{ID: number, Login: "ana"}, Repos: map[string]pbgithub.Repo{"ana/config": {ID: "4242", Owner: "ana", Name: "config", Private: true, CloneURL: "https://github.example.test/ana/config.git", DefaultBranch: "main"}}}}
	var logs bytes.Buffer
	serve := func(cfg config.Config) http.Handler {
		hub := pbgithub.NewService(store, writer, fake, cfg)
		assignments := controlplane.NewConfigAssignmentService(store, writer, "warning")
		assignments.SetTeamRepositoryCheck(func(ctx context.Context, _, repositoryID, token string) (controlplane.TeamRepositoryGrant, error) {
			found, err := hub.TeamTokenRepository(ctx, repositoryID, token)
			return controlplane.TeamRepositoryGrant{SealedToken: found.Sealed, RepositoryID: found.ID, DisplayName: "ana/config", CloneURL: found.CloneURL, Branch: found.DefaultBranch}, err
		})
		return authTestOriginHandler{next: NewRouter(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Auth: accounts, DeviceAuth: devices, GitHub: hub, ConfigAssignments: assignments})}
	}
	router := serve(cfg)
	suffix := fmt.Sprint(number)
	email := "github-token-" + suffix + "@example.test"
	cookies := loginCookies(t, router, "workos_github_token_"+suffix+":"+email+":Owner")
	stranger := loginCookies(t, router, "workos_github_token_other_"+suffix+":other-"+email+":Other")
	owner := userIDByEmail(t, store, email)
	authorization, err := devices.Authorize(ctx, auth.DeviceAuthorizationInput{ClientID: cfg.CLIAuth.ClientID, ClientLabel: "GitHub linking", DeviceType: "desktop", OS: "linux", Scopes: cfg.CLIAuth.AllowedScopes, Network: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := devices.Decide(ctx, authorization.UserCode, owner, true, ""); err != nil {
		t.Fatal(err)
	}
	pb, err := devices.Poll(ctx, auth.DeviceTokenInput{ClientID: cfg.CLIAuth.ClientID, DeviceCode: authorization.DeviceCode, Network: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}

	secret := "github_pat_" + strings.Repeat("s3cret", 12)
	request := func(router http.Handler, method, path string, body any, browser []*http.Cookie, bearer string, want int, contains string) string {
		t.Helper()
		encoded, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		addCookies(req, browser)
		if browser != nil {
			req.Header.Set(auth.CSRFHeaderName, csrfCookie(t, browser))
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want || !strings.Contains(rec.Body.String(), contains) || strings.Contains(rec.Body.String(), "s3cret") {
			t.Fatalf("%s %s = %d %s; want %d %s", method, path, rec.Code, rec.Body.String(), want, contains)
		}
		return rec.Body.String()
	}
	const path = "/v1/github/accounts"
	token := map[string]string{"token": secret}
	// Only a signed-in browser with its CSRF token.
	request(router, "POST", path, token, nil, "", http.StatusUnauthorized, "unauthenticated")
	request(router, "POST", path, token, nil, pb.AccessToken, http.StatusUnauthorized, "")
	noCSRF := httptest.NewRequest("POST", path, strings.NewReader(`{"token":"`+secret+`"}`))
	addCookies(noCSRF, cookies)
	rec := httptest.NewRecorder()
	if router.ServeHTTP(rec, noCSRF); rec.Code != http.StatusForbidden {
		t.Fatalf("without the CSRF token = %d", rec.Code)
	}
	request(router, "POST", path, map[string]string{}, cookies, "", http.StatusBadRequest, "invalid_request")
	request(router, "POST", path, map[string]string{"token": "ghp_s3cret"}, cookies, "", http.StatusBadRequest, "github_token_classic")
	request(router, "POST", path, map[string]string{"token": "s3cret"}, cookies, "", http.StatusBadRequest, "github_token_refused")

	// pb asks, and its console page answers with a token.
	link := func() (id, secret string) {
		t.Helper()
		var out struct {
			Data pbgithub.NativeLink `json:"data"`
		}
		if err := json.Unmarshal([]byte(request(router, "POST", "/v1/github/native-links", map[string]string{}, nil, pb.AccessToken, http.StatusCreated, "")), &out); err != nil {
			t.Fatal(err)
		}
		page, err := url.Parse(out.Data.BrowserURL)
		if err != nil {
			t.Fatal(err)
		}
		return page.Query().Get("link"), page.Fragment
	}
	id, proof := link()
	native := "/v1/github/native-links/" + id
	request(router, "POST", native+"/review", map[string]string{"token": proof}, cookies, "", http.StatusOK, `"token_url":"https://github.com/settings/personal-access-tokens/new?`)
	request(router, "POST", native+"/approve", map[string]string{"token": proof}, cookies, "", http.StatusServiceUnavailable, "provider_unavailable")
	answer := map[string]string{"token": secret, "link_id": id, "link_token": proof}
	request(router, "POST", path, answer, stranger, "", http.StatusForbidden, "github_link_other_account")
	request(router, "POST", path, map[string]string{"token": secret, "link_id": id, "link_token": "wrong"}, cookies, "", http.StatusNotFound, "github_link_unavailable")
	request(router, "GET", "/v1/github/status", nil, cookies, "", http.StatusOK, `"accounts":[]`)
	request(router, "POST", path, answer, cookies, "", http.StatusOK, `"connected_account_id":"`+suffix+`"`)
	request(router, "GET", native, nil, nil, pb.AccessToken, http.StatusOK, `"state":"completed"`)
	request(router, "POST", path, answer, cookies, "", http.StatusConflict, "github_link_used")

	// Again from the console: the same account. Somebody else cannot have it.
	request(router, "POST", path, token, cookies, "", http.StatusOK, `"login":"ana"`)
	request(router, "POST", path, token, stranger, "", http.StatusConflict, "github_identity_conflict")

	// A team's repository, by its owner only.
	team := "token-route-" + suffix
	for _, statement := range []string{`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`,
		`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`} {
		if _, err := store.SQL().ExecContext(ctx, statement, team, owner); err != nil {
			t.Fatal(err)
		}
	}
	teamPath := "/v1/teams/" + team + "/config-repositories"
	request(router, "POST", teamPath, token, nil, "", http.StatusUnauthorized, "unauthenticated")
	request(router, "POST", teamPath, token, nil, pb.AccessToken, http.StatusUnauthorized, "")
	request(router, "POST", teamPath, token, stranger, "", http.StatusForbidden, "")
	request(router, "POST", teamPath, map[string]string{}, cookies, "", http.StatusBadRequest, "invalid_request")
	request(router, "POST", teamPath, map[string]string{"token": "ghp_s3cret"}, cookies, "", http.StatusBadRequest, "github_token_classic")
	request(router, "POST", teamPath, map[string]string{"token": secret, "repository_id": "7"}, cookies, "", http.StatusBadRequest, "github_token_other_repository")
	fake.writes = true
	request(router, "POST", teamPath, token, cookies, "", http.StatusBadRequest, "github_token_writes")
	fake.writes = false
	fake.Repos["ana/site"] = pbgithub.Repo{ID: "7", Owner: "ana", Name: "site", Private: true}
	request(router, "POST", teamPath, token, cookies, "", http.StatusBadRequest, "github_token_many_repositories")
	delete(fake.Repos, "ana/site")
	request(router, "GET", teamPath, nil, cookies, "", http.StatusOK, `"items":[]`)
	for range 2 { // again replaces the token
		request(router, "POST", teamPath, token, cookies, "", http.StatusNoContent, "")
	}
	request(router, "GET", teamPath, nil, cookies, "", http.StatusOK, `"state":"connected"`)
	request(router, "GET", teamPath, nil, nil, pb.AccessToken, http.StatusOK, `"access_token":true`)
	request(router, "GET", teamPath, nil, stranger, "", http.StatusForbidden, "")

	fake.Repos = nil
	request(router, "POST", path, token, cookies, "", http.StatusBadRequest, "github_token_no_repositories")
	withApp := cfg
	withApp.GitHub.AppID, withApp.GitHub.AppSlug = "123", "paperboat-test"
	for _, path := range []string{path, teamPath} {
		request(serve(withApp), "POST", path, token, cookies, "", http.StatusNotFound, "not_on_this_server")
	}
	if strings.Contains(logs.String(), "s3cret") {
		t.Fatal("the token is in the log")
	}
}
