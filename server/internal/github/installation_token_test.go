package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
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
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

func testAppKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

type fakeAppAPI struct {
	installStatus int
	tokenStatus   int
	tokenBody     string
	tokenRequests atomic.Int32
	lastRequest   map[string]any
}

func (f *fakeAppAPI) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || strings.Count(r.Header.Get("Authorization"), ".") != 2 {
			t.Errorf("request without App JWT: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octo/config/installation":
			if f.installStatus != 0 && f.installStatus != http.StatusOK {
				w.WriteHeader(f.installStatus)
				return
			}
			_, _ = w.Write([]byte(`{"id":77}`))
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
			f.tokenRequests.Add(1)
			f.lastRequest = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&f.lastRequest)
			if f.tokenStatus != 0 && f.tokenStatus != http.StatusCreated {
				w.WriteHeader(f.tokenStatus)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(f.tokenBody))
		default:
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	})
}

func scopedTokenBody(permission string, repositoryID int64, expires time.Time) string {
	return fmt.Sprintf(`{"token":"ghs_scoped","expires_at":%q,"permissions":{"contents":%q,"metadata":"read"},"repositories":[{"id":%d}]}`, expires.UTC().Format(time.RFC3339), permission, repositoryID)
}

func newTestMinter(t *testing.T, api *fakeAppAPI, now time.Time) *AppInstallationTokens {
	t.Helper()
	server := httptest.NewServer(api.handler(t))
	t.Cleanup(server.Close)
	minter, err := NewAppInstallationTokens(server.URL, "12345", testAppKeyPEM(t), server.Client())
	if err != nil {
		t.Fatal(err)
	}
	minter.Now = func() time.Time { return now }
	return minter
}

func TestInstallationTokenRequestCarriesExactlyOneRepositoryAndContentsPermission(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for _, permission := range []string{"read", "write"} {
		api := &fakeAppAPI{tokenBody: scopedTokenBody(permission, 4242, now.Add(time.Hour))}
		minter := newTestMinter(t, api, now)
		token, expires, err := minter.MintRepositoryToken(context.Background(), "octo", "config", 4242, permission)
		if err != nil || token != "ghs_scoped" || !expires.Equal(now.Add(time.Hour)) {
			t.Fatalf("%s: token=%q expires=%v err=%v", permission, token, expires, err)
		}
		encoded, _ := json.Marshal(api.lastRequest)
		if want := fmt.Sprintf(`{"permissions":{"contents":%q},"repository_ids":[4242]}`, permission); string(encoded) != want {
			t.Fatalf("%s: token request = %s, want %s", permission, encoded, want)
		}
		// Cached for reuse well inside the lifetime: no second mint.
		if _, _, err := minter.MintRepositoryToken(context.Background(), "octo", "config", 4242, permission); err != nil || api.tokenRequests.Load() != 1 {
			t.Fatalf("%s: second call err=%v mints=%d", permission, err, api.tokenRequests.Load())
		}
		minter.Now = func() time.Time { return now.Add(20 * time.Minute) }
		if _, _, err := minter.MintRepositoryToken(context.Background(), "octo", "config", 4242, permission); err != nil || api.tokenRequests.Load() != 2 {
			t.Fatalf("%s: aged cache err=%v mints=%d", permission, err, api.tokenRequests.Load())
		}
	}
}

func TestInstallationTokenBroaderThanAskedIsRefused(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	exp := now.Add(time.Hour).Format(time.RFC3339)
	for name, body := range map[string]string{
		"write when read asked": scopedTokenBody("write", 4242, now.Add(time.Hour)),
		"two repositories":      fmt.Sprintf(`{"token":"t","expires_at":%q,"permissions":{"contents":"read"},"repositories":[{"id":4242},{"id":1}]}`, exp),
		"other repository":      scopedTokenBody("read", 9, now.Add(time.Hour)),
		"extra permission":      fmt.Sprintf(`{"token":"t","expires_at":%q,"permissions":{"contents":"read","administration":"write"},"repositories":[{"id":4242}]}`, exp),
		"all repositories":      fmt.Sprintf(`{"token":"t","expires_at":%q,"permissions":{"contents":"read"}}`, exp),
	} {
		api := &fakeAppAPI{tokenBody: body}
		minter := newTestMinter(t, api, now)
		if _, _, err := minter.MintRepositoryToken(context.Background(), "octo", "config", 4242, "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) {
			t.Fatalf("%s: err = %v, want ErrRepositoryAccessUnavailable", name, err)
		}
	}
}

func TestInstallationTokenRevokedInstallationFails(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	cases := map[string]*fakeAppAPI{
		"installation removed":    {installStatus: http.StatusNotFound},
		"repository left the App": {tokenStatus: http.StatusUnprocessableEntity},
		"installation suspended":  {tokenStatus: http.StatusForbidden},
		"provider outage":         {tokenStatus: http.StatusBadGateway},
	}
	for name, api := range cases {
		minter := newTestMinter(t, api, now)
		_, _, err := minter.MintRepositoryToken(context.Background(), "octo", "config", 4242, "read")
		want := ErrRepoNotFound
		if name == "provider outage" {
			want = ErrRepositoryAccessUnavailable
		}
		if !errors.Is(err, want) {
			t.Fatalf("%s: err = %v, want %v", name, err, want)
		}
	}
}

type fixedMinter struct {
	token string
	calls []string
}

func (m *fixedMinter) MintRepositoryToken(_ context.Context, owner, name string, id int64, permission string) (string, time.Time, error) {
	m.calls = append(m.calls, fmt.Sprintf("%s/%s/%d/%s", owner, name, id, permission))
	return m.token, time.Now().Add(time.Hour), nil
}

func TestIssueUserRepositoryAccessWithoutAppKeyRefuses(t *testing.T) {
	service := NewService(nil, nil, &FakeClient{}, config.Config{})
	if _, err := service.IssueUserRepositoryAccess(context.Background(), "usr", "4242", "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) {
		t.Fatalf("err = %v, want ErrRepositoryAccessUnavailable (user token must never be leased)", err)
	}
}

// TestIssueUserRepositoryAccessNeverReturnsUserToken: a machine gets the
// installation token minted for that repository, never the stored user token.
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
	minter := &fixedMinter{token: "ghs_scoped"}
	service.SetInstallationTokens(minter)
	access, err := service.IssueUserRepositoryAccess(ctx, userID, "4242", "read")
	if err != nil || access.Token != "ghs_scoped" || access.Token == "ghu_user_token" {
		t.Fatalf("access = %q, %v", access.Token, err)
	}
	if len(minter.calls) != 1 || minter.calls[0] != "octo/config/4242/read" {
		t.Fatalf("mint calls = %v", minter.calls)
	}
	// A minter echoing the user token is refused.
	service.SetInstallationTokens(&fixedMinter{token: "ghu_user_token"})
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, "4242", "read"); !errors.Is(err, ErrRepositoryAccessUnavailable) {
		t.Fatalf("echoed user token err = %v", err)
	}
	// The repository is no longer visible to the owner: refused before minting.
	service.SetInstallationTokens(minter)
	if _, err := service.IssueUserRepositoryAccess(ctx, userID, "999", "read"); !errors.Is(err, ErrRepoNotFound) || len(minter.calls) != 1 {
		t.Fatalf("hidden repo err = %v calls=%v", err, minter.calls)
	}
}
