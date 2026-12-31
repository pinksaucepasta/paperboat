package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

type fakeScopeAPI struct {
	scopeStatus int
	scopeBody   string
	scopeError  string
	// reachedStatus/reachedBody answer GET /repos/octo/config (default 200 {"id":4242}).
	reachedStatus int
	reachedBody   string
	lastRequest   map[string]any
	basicOK       bool
	reachedBearer string
	// userTokenLeaked: a request other than the scoping POST carried the full user token.
	userTokenLeaked bool
}

func (f *fakeScopeAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/applications/Iv1.client/token/scoped" && strings.Contains(r.Header.Get("Authorization"), "ghu_user") {
			f.userTokenLeaked = true
		}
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
		case r.Method == http.MethodGet && r.URL.Path == "/user/installations/77/repositories":
			// What the user reaches through a multi-repository installation: not narrowed to the token's repository.
			_, _ = w.Write([]byte(`{"total_count":3,"repositories":[{"id":4242},{"id":1},{"id":2}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/config":
			f.reachedBearer = r.Header.Get("Authorization")
			if f.reachedStatus != 0 {
				w.WriteHeader(f.reachedStatus)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				return
			}
			body := f.reachedBody
			if body == "" {
				body = `{"id":4242,"name":"config"}`
			}
			_, _ = w.Write([]byte(body))
		default:
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	})
}

func scopedBody(permission string) string {
	return fmt.Sprintf(`{"token":"ghu_scoped","installation":{"repository_selection":"selected","permissions":{"contents":%q,"metadata":"read"},"account":{"login":"Octo"}}}`, permission)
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
		token, expires, err := newTestScoper(t, api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, permission)
		if err != nil || token != "ghu_scoped" || expires.IsZero() {
			t.Fatalf("%s: token=%q err=%v", permission, token, err)
		}
		encoded, _ := json.Marshal(api.lastRequest)
		if want := fmt.Sprintf(`{"access_token":"ghu_user","permissions":{"contents":%q},"repository_ids":[4242],"target":"octo"}`, permission); string(encoded) != want {
			t.Fatalf("%s: request = %s, want %s", permission, encoded, want)
		}
		if !api.basicOK || api.reachedBearer != "Bearer ghu_scoped" || api.userTokenLeaked {
			t.Fatalf("%s: basic auth=%t reach check bearer=%q user token leaked=%t", permission, api.basicOK, api.reachedBearer, api.userTokenLeaked)
		}
	}
}

func TestScopedTokenBroaderThanAskedIsRefused(t *testing.T) {
	cases := map[string]*fakeScopeAPI{
		"write when read asked": {scopeBody: scopedBody("write")},
		"extra permission":      {scopeBody: `{"token":"t","installation":{"repository_selection":"selected","permissions":{"contents":"read","administration":"write"}}}`},
		"all repositories":      {scopeBody: `{"token":"t","installation":{"repository_selection":"all","permissions":{"contents":"read"}}}`},
		"another account":       {scopeBody: `{"token":"t","installation":{"repository_selection":"selected","permissions":{"contents":"read"},"account":{"login":"someone-else"}}}`},
		"reaches other repo":    {scopeBody: scopedBody("read"), reachedBody: `{"id":9}`},
		"reach check refused":   {scopeBody: scopedBody("read"), reachedStatus: http.StatusForbidden},
		"echoes the user token": {scopeBody: `{"token":"ghu_user","installation":{"repository_selection":"selected","permissions":{"contents":"read"}}}`},
	}
	for name, api := range cases {
		if token, _, err := newTestScoper(t, api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) || token != "" {
			t.Fatalf("%s: token=%q err=%v, want refusal", name, token, err)
		}
	}
}

// G-34/P-09: the check called GET /user/installations/repositories, which GitHub answers 404, so every issuance failed
// as "repository not found". Its replacement must not assume a listing narrowed to the token: the App installation
// here covers three repositories (the fake's /user/installations/77/repositories), and the grant still succeeds
// because the narrowed token is checked by reaching the asked repository, with the scoped token only.
func TestScopedTokenOnAMultiRepositoryInstallation(t *testing.T) {
	api := &fakeScopeAPI{scopeBody: scopedBody("read")}
	token, _, err := newTestScoper(t, api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, "read")
	if err != nil || token != "ghu_scoped" || api.reachedBearer != "Bearer ghu_scoped" || api.userTokenLeaked {
		t.Fatalf("token=%q err=%v bearer=%q leaked=%t", token, err, api.reachedBearer, api.userTokenLeaked)
	}
}

// The narrowed token cannot see the repository it was just scoped to (GitHub answers 404 for a private repository a
// token cannot reach): final, the owner reconnects or picks another repository. A 403 there stays retryable.
func TestScopedTokenThatDoesNotReachTheRepositoryIsFinal(t *testing.T) {
	_, _, err := newTestScoper(t, &fakeScopeAPI{scopeBody: scopedBody("read"), reachedStatus: http.StatusNotFound}).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, "read")
	if !errors.Is(err, ErrRepositoryUnreachable) || errors.Is(err, ErrRepositoryAccessUnavailable) {
		t.Fatalf("scoped 404 = %v, want final ErrRepositoryUnreachable", err)
	}
	_, _, err = newTestScoper(t, &fakeScopeAPI{scopeBody: scopedBody("read"), reachedStatus: http.StatusForbidden}).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, "read")
	if errors.Is(err, ErrRepositoryUnreachable) || !errors.Is(err, ErrRepositoryAccessUnavailable) {
		t.Fatalf("scoped 403 = %v, want retryable", err)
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
		token, _, err := newTestScoper(t, &fakeScopeAPI{scopeStatus: status}).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, "read")
		if !errors.Is(err, want) || token != "" {
			t.Fatalf("status %d: token=%q err=%v, want %v", status, token, err, want)
		}
	}
	// Without the client credentials there is no request and no token.
	if _, _, err := (HTTPScopedTokens{}).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) {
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
		{&fakeScopeAPI{scopeBody: scopedBody("read"), reachedStatus: http.StatusForbidden}, "checking the scoped token: github repository not found: github status 403"},
	} {
		_, _, err := newTestScoper(t, test.api).ScopeRepositoryToken(context.Background(), "ghu_user", "octo", "config", 4242, "read")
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

func (m *fixedScoper) ScopeRepositoryToken(_ context.Context, userToken, owner, _ string, id int64, permission string) (string, time.Time, error) {
	m.calls = append(m.calls, fmt.Sprintf("%s/%s/%d/%s", userToken, owner, id, permission))
	return m.token, time.Now().Add(time.Hour), m.err
}

func TestIssueUserRepositoryAccessWithoutScoperRefuses(t *testing.T) {
	cfg := config.Config{}
	cfg.GitHub.AppID = "1"
	service := NewService(nil, nil, &FakeClient{}, cfg)
	if _, err := service.IssueUserRepositoryAccess(context.Background(), "usr", "1", "4242", "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) {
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
	userID, account := "usr_gh_scoped_"+suffix, suffix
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
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.github_accounts (user_id, token_ciphertext, login, account_id)
		 VALUES ($1, $2, 'octo', $3)`, userID, ciphertext, account); err != nil {
		t.Fatal(err)
	}
	client := &FakeClient{Repos: map[string]Repo{"config": {ID: "4242", Owner: "octo", Name: "config", DefaultBranch: "main", CloneURL: "https://github.com/octo/config.git", Private: true}}}
	service := NewService(store, audit.NewWriter(store), client, cfg)
	scoper := &fixedScoper{token: "ghu_scoped"}
	service.scoper = scoper
	for _, permission := range []string{"read", "write"} {
		access, err := service.IssueUserRepositoryAccess(ctx, userID, account, "4242", permission)
		if err != nil || access.Token != "ghu_scoped" || access.ExpiresAt.After(time.Now().Add(16*time.Minute)) {
			t.Fatalf("%s: access = %q %v, %v", permission, access.Token, access.ExpiresAt, err)
		}
	}
	if len(scoper.calls) != 2 || scoper.calls[0] != "ghu_user_token/octo/4242/read" || scoper.calls[1] != "ghu_user_token/octo/4242/write" {
		t.Fatalf("scope calls = %v", scoper.calls)
	}
	// Narrowing fails: refused, no fallback to the full token.
	service.scoper = &fixedScoper{err: ErrRepositoryAccessUnavailable}
	if access, err := service.IssueUserRepositoryAccess(ctx, userID, account, "4242", "read"); err == nil || access.Token != "" {
		t.Fatalf("failed narrowing: access=%q err=%v", access.Token, err)
	}
	// A scoper echoing the user token is refused.
	service.scoper = &fixedScoper{token: "ghu_user_token"}
	if access, err := service.IssueUserRepositoryAccess(ctx, userID, account, "4242", "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) || access.Token != "" {
		t.Fatalf("echoed user token: access=%q err=%v", access.Token, err)
	}
	// The repository is no longer visible to the owner: refused before narrowing.
	service.scoper = scoper
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, account, "999", "read"); !errors.Is(err, ErrRepoNotFound) || len(scoper.calls) != 2 {
		t.Fatalf("hidden repo err = %v calls=%v", err, scoper.calls)
	}
	// P-09: that answer is final (reconnect or pick another repository); a failed narrowing is not.
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, account, "999", "read"); !errors.Is(err, ErrRepositoryUnreachable) {
		t.Fatalf("hidden repo err = %v, want ErrRepositoryUnreachable", err)
	}
	service.scoper = &fixedScoper{err: fmt.Errorf("%w: github status 403: rate limited", ErrRepoNotFound)}
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, account, "4242", "read"); err == nil || errors.Is(err, ErrRepositoryUnreachable) {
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

// Reconnecting GitHub (or re-provisioning the config repository) moves the config topic of the machines that sync
// with that owner's repositories, so a machine parked on repository_unreachable retries now, not at its fallback.
func TestOwnerReconnectWakesItsConfigMachines(t *testing.T) {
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
	account, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	machines := map[string]string{}
	for _, who := range []string{"owner", "other"} {
		user, env, machine, repo := "usr_wake_"+who+suffix, "env_wake_"+who+suffix, "mch_wake_"+who+suffix, "cfgrepo_wake_"+who+suffix
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, []any{user, "workos_" + user, user + "@example.test"}},
			{`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,$3)`, []any{env, "workspace_" + env, user}},
			{`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,seat_state) VALUES ($1,$2,$3,'machine','linux','arm64','/workspace','occupied')`, []any{machine, user, env}},
			{`INSERT INTO paperboat.control_config_repositories (id,owner_user_id,provider,external_ref,display_name,provider_account_id) VALUES ($1,$2,'github',$1,'Config',$3)`, []any{repo, user, suffix}},
			{`INSERT INTO paperboat.control_config_assignments (id,environment_id,repository_id,machine_id) VALUES ($1,$2,$3,$4)`, []any{"cfgasn_wake_" + who + suffix, env, repo, machine}},
		} {
			if _, err := store.SQL().ExecContext(ctx, statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
		machines[who] = machine
	}
	generation := func(machine string) int64 {
		t.Helper()
		var value int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='config'),0)`, machine).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	owner := "usr_wake_owner" + suffix
	// Another repository of theirs has the GitHub one's name already.
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_config_repositories (id,owner_user_id,provider,external_ref,display_name,credential_capability) VALUES ($1,$2,'git','/srv/config.git',$3,'machine_repository')`, "cfgrepo_named_"+suffix, owner, "Wake-"+suffix+"/config"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{}
	cfg.Secrets.EncryptionKey = "wake-test-encryption-key"
	cfg.GitHub.OAuthScopes = []string{"repo"}
	cfg.GitHub.AppID = "1" // requireApp only checks the installation when an App is configured
	// NotInstalled stops CompleteOAuth's own provisioning before storeRepo, so each step below covers one call site.
	service := NewService(store, audit.NewWriter(store), &FakeClient{NotInstalled: true, User: GitHubUser{ID: account, Login: "wake-" + suffix}}, cfg)
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"CompleteOAuth", func() error {
			_, err := service.CompleteOAuth(ctx, owner, "code", "https://example.test/callback")
			return err
		}},
		{"storeRepo", func() error {
			return service.storeRepo(ctx, owner, account, "wake-"+suffix, Repo{ID: "wake-repo-" + suffix, Owner: "wake-" + suffix, Name: "config", DefaultBranch: "main", Private: true})
		}},
	} {
		ownerBefore, otherBefore := generation(machines["owner"]), generation(machines["other"])
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if generation(machines["owner"]) != ownerBefore+1 || generation(machines["other"]) != otherBefore {
			t.Fatalf("%s: config generations owner %d->%d other %d->%d", step.name, ownerBefore, generation(machines["owner"]), otherBefore, generation(machines["other"]))
		}
	}
	var name string
	if err := store.SQL().QueryRowContext(ctx, `SELECT display_name FROM paperboat.control_config_repositories WHERE owner_user_id=$1 AND external_ref=$2`, owner, "wake-repo-"+suffix).Scan(&name); err != nil || name != "wake-"+suffix+"/config-2" {
		t.Fatalf("a GitHub repository with the name of another: %q %v", name, err)
	}
}
