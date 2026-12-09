package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestGitHubAppAuthorizationDoesNotRequestClassicOAuthScopes(t *testing.T) {
	cfg := config.Default()
	cfg.Secrets.GitHubClientID = "client-id"
	cfg.GitHub.AppID = "123"
	service := NewService(nil, nil, nil, cfg)

	authorizationURL, err := service.OAuthAuthorizeURL("state", "https://app.example.test/github/callback")
	if err != nil {
		t.Fatalf("OAuthAuthorizeURL: %v", err)
	}
	if strings.Contains(authorizationURL, "scope=") {
		t.Fatalf("GitHub App authorization requested classic OAuth scopes: %s", authorizationURL)
	}
	if missing := missingScopes(nil, service.requiredOAuthScopes()); len(missing) != 0 {
		t.Fatalf("GitHub App token unexpectedly requires classic scopes: %v", missing)
	}
}

// Switching accounts asks GitHub for its account picker; a plain connect does not (it would add a click for everyone).
func TestSwitchAccountAuthorizationShowsGitHubsAccountPicker(t *testing.T) {
	cfg := config.Default()
	cfg.Secrets.GitHubClientID = "client-id"
	service := NewService(nil, nil, nil, cfg)
	plain, err := service.OAuthAuthorizeURL("state", "https://app.example.test/github/callback")
	if err != nil || strings.Contains(plain, "prompt=") {
		t.Fatalf("plain connect = %q err=%v", plain, err)
	}
	switched, err := service.ConnectURL(context.Background(), "user", "state", "https://app.example.test/github/callback", true)
	if err != nil || !strings.Contains(switched, "prompt=select_account") || !strings.Contains(switched, "state=state") {
		t.Fatalf("switch account = %q err=%v", switched, err)
	}
}

// A suspended account or revoked grant (401/403 on the user's own token) needs a reconnect; rate limits and
// other failures do not.
func TestCredentialRefusedOnlyForUnauthorizedOrForbidden(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{APIError{StatusCode: http.StatusUnauthorized, Message: "Bad credentials"}, true},
		{fmt.Errorf("check: %w", APIError{StatusCode: http.StatusForbidden, Message: "Sorry. Your account was suspended."}), true},
		{APIError{StatusCode: http.StatusForbidden, Message: "Resource protected by organization SAML enforcement."}, false},
		{APIError{StatusCode: http.StatusForbidden, Message: "You have exceeded a secondary rate limit."}, false},
		{APIError{StatusCode: http.StatusNotFound}, false},
		{APIError{StatusCode: http.StatusBadGateway}, false},
		{errors.New("network down"), false},
		{nil, false},
	} {
		if got := credentialRefused(tc.err); got != tc.want {
			t.Errorf("credentialRefused(%v) = %t, want %t", tc.err, got, tc.want)
		}
	}
}

func TestAlreadyExistsValidationOnlyMatchesSpecificGitHubError(t *testing.T) {
	err := APIError{
		StatusCode: http.StatusUnprocessableEntity,
		Message:    "Validation Failed",
		Errors: []APIErrorDetail{{
			Code: "already_exists",
		}},
	}
	if !isAlreadyExistsValidation(err) {
		t.Fatal("expected already_exists validation to be ignored")
	}
}

func TestGitHubOutcomeUncertainClassification(t *testing.T) {
	if !githubOutcomeUncertain(context.DeadlineExceeded) {
		t.Fatal("network timeout must be outcome-unknown")
	}
	if !githubOutcomeUncertain(APIError{StatusCode: http.StatusBadGateway}) {
		t.Fatal("5xx response must be outcome-unknown")
	}
	if githubOutcomeUncertain(APIError{StatusCode: http.StatusUnprocessableEntity}) {
		t.Fatal("validation response must be definitive")
	}
}

func TestOAuthProviderFailuresKeepFiniteStatusAndOriginalCause(t *testing.T) {
	const privateDetail = "PRIVATE_GITHUB_RESPONSE"
	t.Run("token endpoint status is retained without body text", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(privateDetail))
		}))
		defer server.Close()

		_, err := (HTTPClient{TokenURL: server.URL, Client: server.Client()}).ExchangeOAuthCode(context.Background(), OAuthExchangeInput{
			Code: "one-time-code", RedirectURI: "https://api.example.test/callback", ClientID: "client", ClientSecret: "secret",
		})
		var providerErr APIError
		if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusBadRequest {
			t.Fatalf("OAuth status error = %T %v", err, err)
		}
		if !providerErr.OAuthCredentialRejected() || providerErr.Message != "" || strings.Contains(err.Error(), privateDetail) {
			t.Fatal("OAuth token endpoint body escaped into the error")
		}
	})

	t.Run("current-user status retains typed cause safely", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/user" {
				t.Fatalf("unexpected GitHub API path %q", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"` + privateDetail + `"}`))
		}))
		defer server.Close()

		_, err := (HTTPClient{BaseURL: server.URL + "/", Client: server.Client()}).CurrentUser(context.Background(), "oauth-access-token")
		var providerErr APIError
		if !errors.As(err, &providerErr) || providerErr.StatusCode != http.StatusUnauthorized || providerErr.Cause == nil {
			t.Fatalf("GitHub current-user error = %#v (%T %v)", providerErr, err, err)
		}
		if !providerErr.OAuthCredentialRejected() || providerErr.Message != "" || strings.Contains(err.Error(), privateDetail) {
			t.Fatal("GitHub current-user response body escaped into the error")
		}
	})
}

type githubErrorMessageProbe struct{}

func (e *githubErrorMessageProbe) Error() string {
	return "private token must not be persisted"
}

func (*githubErrorMessageProbe) Unwrap() error { return syscall.ECONNREFUSED }

func TestGitHubProvisioningErrorSummaryUsesSafeCause(t *testing.T) {
	err := &githubErrorMessageProbe{}
	summary := githubProvisioningErrorSummary(context.Background(), err)
	if !strings.Contains(summary, "cause=connection_refused") || strings.Contains(summary, "private token") {
		t.Fatalf("unsafe or unhelpful provisioning diagnostic: %q", summary)
	}
}

func TestAlreadyExistsValidationDoesNotHideOther422Errors(t *testing.T) {
	err := APIError{
		StatusCode: http.StatusUnprocessableEntity,
		Message:    "Validation Failed",
		Errors: []APIErrorDetail{{
			Code:    "invalid",
			Message: "branch already exists with invalid configuration",
		}},
	}
	if isAlreadyExistsValidation(err) {
		t.Fatal("invalid validation error was incorrectly ignored")
	}
	if isAlreadyExistsValidation(errors.New("github api request failed: status 422")) {
		t.Fatal("plain 422 error string was incorrectly ignored")
	}
}

func TestHTTPClientListReposPaginates(t *testing.T) {
	page1 := make([]map[string]any, 100)
	for i := range page1 {
		page1[i] = map[string]any{"id": i, "name": "repo", "default_branch": "main", "clone_url": "https://github.com/o/repo.git", "owner": map[string]any{"login": "o"}}
	}
	var gotPages []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/repos" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("per_page") != "100" || q.Get("sort") != "updated" {
			t.Fatalf("unexpected query %q", r.URL.RawQuery)
		}
		gotPages = append(gotPages, q.Get("page"))
		w.Header().Set("Content-Type", "application/json")
		switch q.Get("page") {
		case "1":
			w.Header().Set("Link", `<`+srv.URL+`/user/repos?page=2&per_page=100&sort=updated>; rel="next"`)
			_ = json.NewEncoder(w).Encode(page1)
		case "2":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 999, "name": "last", "default_branch": "dev", "clone_url": "https://github.com/o/last.git", "owner": map[string]any{"login": "o"}}})
		default:
			t.Fatalf("unexpected page %q", q.Get("page"))
		}
	}))
	defer srv.Close()

	client := HTTPClient{BaseURL: srv.URL}
	repos, err := client.ListRepos(context.Background(), "tok")
	if err != nil {
		t.Fatalf("ListRepos: %v", err)
	}
	if len(repos) != 101 {
		t.Fatalf("repos = %d, want 101", len(repos))
	}
	if len(gotPages) != 2 || gotPages[0] != "1" || gotPages[1] != "2" {
		t.Fatalf("requested pages = %v", gotPages)
	}
	if repos[100].Name != "last" || repos[100].DefaultBranch != "dev" {
		t.Fatalf("last repo = %+v", repos[100])
	}
}

func TestHTTPClientListReposPreservesRepositoryIDExactly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1310688414,"name":"config","default_branch":"main","clone_url":"https://github.com/o/config.git","private":true,"owner":{"login":"o"}}]`))
	}))
	defer srv.Close()

	repos, err := (HTTPClient{BaseURL: srv.URL}).ListRepos(context.Background(), "tok")
	if err != nil {
		t.Fatalf("ListRepos: %v", err)
	}
	if len(repos) != 1 || repos[0].ID != "1310688414" {
		t.Fatalf("repository ID = %q, want exact decimal provider ID", repos[0].ID)
	}
}

func TestFakeClientListReposSorted(t *testing.T) {
	fake := &FakeClient{Repos: map[string]Repo{
		"o/beta":  {Owner: "o", Name: "beta"},
		"o/alpha": {Owner: "o", Name: "alpha"},
	}}
	repos, err := fake.ListRepos(context.Background(), "tok")
	if err != nil {
		t.Fatalf("ListRepos: %v", err)
	}
	if len(repos) != 2 || repos[0].Name != "alpha" || repos[1].Name != "beta" {
		t.Fatalf("repos = %+v", repos)
	}
}
