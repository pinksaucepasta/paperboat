package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func tokenConfig() config.Config {
	cfg := config.Config{}
	cfg.Secrets.EncryptionKey = "access-token-test-encryption-key"
	cfg.GitHub.OAuthAuthorizeURL = "https://github.example.test/login/oauth/authorize"
	cfg.GitHub.OAuthScopes = []string{"repo"} // for an OAuth app: such a token has none
	return cfg
}

func TestTokenPageComesFromTheConfiguredHost(t *testing.T) {
	cfg := tokenConfig()
	page := NewService(nil, nil, nil, cfg).tokenURL()
	if !strings.HasPrefix(page, "https://github.example.test/settings/personal-access-tokens/new?") || !strings.Contains(page, "contents=write") || !strings.Contains(page, "expires_in=none") {
		t.Fatalf("token page = %q", page)
	}
	cfg.GitHub.AppID = "1"
	if page := NewService(nil, nil, nil, cfg).tokenURL(); page != "" {
		t.Fatalf("token page beside an app = %q", page)
	}
}

func TestAccountsConnectedWithAnAccessToken(t *testing.T) {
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
	number := time.Now().UnixNano()
	account, user, other := fmt.Sprint(number), fmt.Sprintf("usr_token_%d", number), fmt.Sprintf("usr_token_other_%d", number)
	for _, id := range []string{user, other} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$1,$2,'active')`, id, id+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}

	token := func(name string) string { return accessTokenPrefix + name + strings.Repeat("x", 60) }
	good, renewed, empty, expired := token("good"), token("renewed"), token("empty"), token("expired")
	expires := time.Now().UTC().Add(300 * 24 * time.Hour).Truncate(time.Second)
	var requests atomic.Int32
	var revoked atomic.Bool
	gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		ends := expires
		switch bearer {
		case good, renewed, empty:
		case expired:
			ends = time.Now().UTC().Add(-time.Hour)
		default:
			bearer = ""
		}
		if bearer == "" || revoked.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
			return
		}
		w.Header().Set("github-authentication-token-expiration", ends.Format("2006-01-02 15:04:05 UTC"))
		repository := `{"id":4242,"name":"config","private":true,"default_branch":"main","clone_url":"https://github.example.test/ana/config.git","owner":{"login":"ana"}}`
		switch r.URL.Path {
		case "/user":
			fmt.Fprintf(w, `{"id":%d,"login":"ana"}`, number)
		case "/user/repos":
			if bearer == empty {
				repository = ""
			}
			fmt.Fprintf(w, `[%s]`, repository)
		case "/repositories/4242":
			fmt.Fprint(w, repository)
		case "/repos/ana/config/commits/heads/main":
			fmt.Fprint(w, "c0ffee")
		case "/repos/ana/config/commits/heads/none":
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"message":"Git Repository is empty."}`)
		case "/repos/ana/config/contents/shared.jsonc":
			if r.URL.Query().Get("ref") != "c0ffee" {
				t.Errorf("read at %q", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"type":"file","encoding":"base64","content":"e30="}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(gitHub.Close)
	client := HTTPClient{BaseURL: gitHub.URL, Client: gitHub.Client()}
	service := NewService(store, audit.NewWriter(store), client, tokenConfig())
	connect := func(who, token string) (Connection, error) {
		t.Helper()
		connection, err := service.ConnectToken(ctx, who, token, NativeLinkProof{})
		if text := fmt.Sprintf("%v %+v", err, connection); strings.Contains(text, strings.TrimSpace(token)) {
			t.Fatal("the token is in the answer or the error")
		}
		return connection, err
	}

	// Refused by its shape: GitHub is not asked, and nothing is stored.
	for refused, want := range map[string]error{
		"ghp_" + strings.Repeat("a", 36): ErrTokenClassic, "gho_" + strings.Repeat("a", 36): ErrTokenRefused,
		"github_pat_short": ErrTokenRefused, good + "\r\nX-Other: 1": ErrTokenRefused, token(strings.Repeat("y", 300)): ErrTokenRefused,
	} {
		if _, err := connect(user, refused); !errors.Is(err, want) {
			t.Fatalf("refused with %v, want %v", err, want)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("GitHub was asked about a token of the wrong shape")
	}
	for refused, want := range map[string]error{token("unknown"): ErrTokenRefused, expired: ErrTokenRefused, empty: ErrTokenNoRepositories} {
		if _, err := connect(user, refused); !errors.Is(err, want) {
			t.Fatalf("refused with %v, want %v", err, want)
		}
	}
	if status, err := service.Status(ctx, user); err != nil || len(status.Accounts) != 0 || status.TokenURL == "" {
		t.Fatalf("status before = %+v %v", status, err)
	}

	connection, err := connect(user, " "+good+"\n")
	if err != nil || connection.ConnectedAccountID != account || len(connection.Accounts) != 1 || connection.Accounts[0].Login != "ana" ||
		connection.Accounts[0].ReconnectRequired || connection.Accounts[0].InstallRequired || len(connection.Accounts[0].MissingScopes) != 0 || connection.ConfigRepoProvisioned {
		t.Fatalf("connected = %+v %v", connection, err)
	}
	stored := func() (cipher, refresh []byte, ends time.Time) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT token_ciphertext,refresh_token_ciphertext,expires_at FROM paperboat.github_accounts WHERE account_id=$1 AND user_id=$2`, number, user).Scan(&cipher, &refresh, &ends); err != nil {
			t.Fatal(err)
		}
		return cipher, refresh, ends
	}
	cipher, refresh, ends := stored()
	if bytes.Contains(cipher, []byte(accessTokenPrefix)) || refresh != nil || !ends.Equal(expires) {
		t.Fatalf("stored in the clear, with a refresh token, or until %v instead of %v", ends, expires)
	}
	// Somebody else cannot take the account; its owner replaces the token by connecting again.
	if _, err := connect(other, good); !errors.Is(err, ErrIdentityLinkedToAnotherUser) {
		t.Fatalf("connected by somebody else: %v", err)
	}
	if again, err := connect(user, renewed); err != nil || len(again.Accounts) != 1 {
		t.Fatalf("replaced = %+v %v", again, err)
	}
	var audited, leaked int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE metadata::text LIKE '%github_pat_%') FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type='github.connected'`, user).Scan(&audited, &leaked); err != nil || audited != 1 || leaked != 0 {
		t.Fatalf("audit events = %d, with the token %d, %v", audited, leaked, err)
	}

	// Repositories come from the listing as with an app, and a machine's access is the token itself.
	if page, err := service.RepositoryInventory(ctx, user, "", 50, true); err != nil || len(page.Items) != 1 || page.Items[0].ID != "4242" || len(page.Failed) != 0 {
		t.Fatalf("repositories = %+v %v", page, err)
	}
	if _, through, err := service.ResolvePrivateRepository(ctx, user, "4242"); err != nil || through != account {
		t.Fatalf("resolved through %q, %v", through, err)
	}
	for _, permission := range []string{"read", "write"} {
		if access, err := service.IssueUserRepositoryAccess(ctx, user, account, "4242", permission); err != nil || access.Token != renewed || access.ExpiresAt.After(time.Now().Add(16*time.Minute)) {
			t.Fatalf("%s access until %v, %v", permission, access.ExpiresAt, err)
		}
	}
	for name, ask := range map[string][2]string{"another person": {other, "4242"}, "a repository not chosen for the token": {user, "999"}} {
		if access, err := service.IssueUserRepositoryAccess(ctx, ask[0], account, ask[1], "read"); !errors.Is(err, ErrRepositoryUnreachable) || access.Token != "" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for path, want := range map[string]RepositoryFile{"shared.jsonc": {Commit: "c0ffee", Content: "{}"}, "missing.jsonc": {Commit: "c0ffee"}} {
		if file, ok, err := service.ReadRepositoryFile(ctx, user, account, "4242", "main", path); err != nil || !ok || file != want {
			t.Fatalf("%s = %+v %t %v", path, file, ok, err)
		}
	}
	if file, _, err := service.ReadRepositoryFile(ctx, user, account, "4242", "none", "shared.jsonc"); err != nil || file != (RepositoryFile{}) {
		t.Fatalf("a branch without commits = %+v %v", file, err)
	}
	if _, _, err := service.ReadRepositoryFile(ctx, other, account, "4242", "main", "shared.jsonc"); !errors.Is(err, ErrRepositoryUnreachable) {
		t.Fatalf("read by somebody else: %v", err)
	}

	// The operator adds an app: the whole token goes nowhere any more, not even to be narrowed.
	appConfig := tokenConfig()
	appConfig.GitHub.AppID = "1"
	withApp := NewService(store, audit.NewWriter(store), client, appConfig)
	scoper := &fixedScoper{token: "scoped"}
	withApp.scoper = scoper
	if access, err := withApp.IssueUserRepositoryAccess(ctx, user, account, "4242", "read"); !errors.Is(err, ErrRepositoryUnreachable) || access.Token != "" || len(scoper.calls) != 0 {
		t.Fatalf("beside an app: %v", err)
	}
	if status, err := withApp.Status(ctx, user); err != nil || !status.Accounts[0].ReconnectRequired || status.TokenURL != "" {
		t.Fatalf("status beside an app = %+v %v", status, err)
	}
	if _, ok, err := withApp.ReadRepositoryFile(ctx, user, account, "4242", "main", "shared.jsonc"); ok || err != nil {
		t.Fatalf("the server read a file beside an app: %v", err)
	}
	if _, err := withApp.ConnectToken(ctx, user, good, NativeLinkProof{}); !errors.Is(err, ErrClientNotConfigured) {
		t.Fatalf("a token beside an app: %v", err)
	}

	ended := func(why string) {
		t.Helper()
		if status, err := service.Status(ctx, user); err != nil || !status.Accounts[0].ReconnectRequired {
			t.Fatalf("%s: status = %+v %v", why, status, err)
		}
		if page, err := service.RepositoryInventory(ctx, user, "", 50, true); err != nil || len(page.Failed) != 1 || page.Failed[0].Code != "github_reconnect_required" {
			t.Fatalf("%s: repositories = %+v %v", why, page, err)
		}
		if access, err := service.IssueUserRepositoryAccess(ctx, user, account, "4242", "read"); !errors.Is(err, ErrRepositoryUnreachable) || access.Token != "" || strings.Contains(err.Error(), renewed) {
			t.Fatalf("%s: access %v", why, err)
		}
	}
	revoked.Store(true)
	ended("deleted on GitHub")
	revoked.Store(false)
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.github_accounts SET expires_at=now()-interval '1 hour' WHERE user_id=$1`, user); err != nil {
		t.Fatal(err)
	}
	ended("expired")
	if status, err := service.Disconnect(ctx, user, account); err != nil || len(status.Accounts) != 0 {
		t.Fatalf("disconnected = %+v %v", status, err)
	}
}

func TestOnlyFinalAnswersEndAnAccessToken(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{APIError{StatusCode: http.StatusUnauthorized, Message: "Bad credentials"}, true},
		{APIError{StatusCode: http.StatusForbidden, Message: "Resource not accessible by personal access token"}, true},
		{APIError{StatusCode: http.StatusForbidden, Message: "You have exceeded a secondary rate limit."}, false},
		{APIError{StatusCode: http.StatusBadGateway}, false},
		{nil, false},
	} {
		if got := accessTokenEnded(tc.err); got != tc.want {
			t.Errorf("accessTokenEnded(%v) = %t", tc.err, got)
		}
	}
}
