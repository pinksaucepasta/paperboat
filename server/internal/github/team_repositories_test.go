package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// appAPI answers as GitHub for the App: token is the reply to the installation token request.
type appAPI struct {
	t       *testing.T
	key     *rsa.PublicKey
	status  int
	token   string
	request string
}

func (a *appAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		a.t.Errorf("%s %s without the App's proof", r.Method, r.URL.Path)
		return
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss      string
		Iat, Exp int64
	}
	if rsa.VerifyPKCS1v15(a.key, crypto.SHA256, digest[:], signature) != nil || json.Unmarshal(claims, &c) != nil || c.Iss != "1234" || c.Exp-c.Iat > 600 {
		a.t.Errorf("proof is not GitHub's: %s", claims)
	}
	if a.status != 0 {
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.token)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /repos/acme/config/installation":
		_, _ = io.WriteString(w, `{"id":77}`)
	case "POST /app/installations/77/access_tokens":
		body, _ := io.ReadAll(r.Body)
		a.request = string(body)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, a.token)
	default:
		a.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
	}
}

func newAppAPI(t *testing.T) (*appAPI, *AppTokens) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	api := &appAPI{t: t, key: &key.PublicKey}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewAppTokens(server.URL, "1234", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})), server.Client()); err != nil {
		t.Fatalf("PKCS#8 key: %v", err)
	}
	app, err := NewAppTokens(server.URL, "1234", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return api, app
}

func installationToken(permissions, repositories string) string {
	return fmt.Sprintf(`{"token":"ghs_one","expires_at":%q,"permissions":%s,"repositories":%s}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339), permissions, repositories)
}

func TestATeamTokenReadsOneRepositoryAndNothingElse(t *testing.T) {
	api, app := newAppAPI(t)
	service := &Service{app: app}
	const one = `[{"id":4242,"private":true}]`
	api.token = installationToken(`{"contents":"read","metadata":"read"}`, one)
	access, err := service.IssueTeamRepositoryAccess(context.Background(), 77, "4242")
	if err != nil || access.Token != "ghs_one" || time.Until(access.ExpiresAt) > 15*time.Minute {
		t.Fatalf("expires=%s err=%v", access.ExpiresAt, err)
	}
	if api.request != `{"permissions":{"contents":"read"},"repository_ids":[4242]}` {
		t.Fatalf("asked GitHub for %s", api.request)
	}
	for name, answer := range map[string]string{
		"may write":        installationToken(`{"contents":"write","metadata":"read"}`, one),
		"may do more":      installationToken(`{"contents":"read","metadata":"read","issues":"read"}`, one),
		"two repositories": installationToken(`{"contents":"read","metadata":"read"}`, `[{"id":4242,"private":true},{"id":1,"private":true}]`),
		"another one":      installationToken(`{"contents":"read","metadata":"read"}`, `[{"id":1,"private":true}]`),
		"all repositories": installationToken(`{"contents":"read","metadata":"read"}`, `[]`),
	} {
		api.token = answer
		if access, err := service.IssueTeamRepositoryAccess(context.Background(), 77, "4242"); err == nil || access.Token != "" {
			t.Errorf("a token that %s was used", name)
		} else if strings.Contains(err.Error(), "ghs_one") {
			t.Errorf("%s: the token is in the error", name)
		}
	}
	api.token = installationToken(`{"contents":"read","metadata":"read"}`, `[{"id":4242,"private":false}]`)
	if _, err := service.IssueTeamRepositoryAccess(context.Background(), 77, "4242"); !errors.Is(err, ErrRepoNotPrivate) {
		t.Errorf("a repository made public: %v", err)
	}
}

func TestOnlyGitHubsFinalAnswerEndsATeamConnection(t *testing.T) {
	api, app := newAppAPI(t)
	service := &Service{app: app}
	for _, test := range []struct {
		status int
		body   string
		ended  bool
	}{
		{404, `{"message":"Not Found"}`, true},
		{422, `{"message":"There is at least one repository that does not exist or is not accessible to the parent installation."}`, true},
		{403, `{"message":"This installation has been suspended"}`, true},
		{403, `{"message":"API rate limit exceeded"}`, false},
		{401, `{"message":"A JSON web token could not be decoded"}`, false},
		{500, `{}`, false},
	} {
		api.status, api.token = test.status, test.body
		_, err := service.IssueTeamRepositoryAccess(context.Background(), 77, "4242")
		if err == nil || errors.Is(err, ErrRepositoryUnreachable) != test.ended {
			t.Errorf("%d %s: %v", test.status, test.body, err)
		}
	}
	if _, err := (&Service{}).IssueTeamRepositoryAccess(context.Background(), 77, "4242"); !errors.Is(err, ErrTeamConnectionsUnavailable) {
		t.Errorf("without the App's key: %v", err)
	}
}

func TestOnlyAnAdminOfTheRepositoryGivesItToATeam(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/user/installations/77/repositories") || r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=2>; rel="next"`)
			_, _ = io.WriteString(w, `{"repositories":[{"id":1,"permissions":{"admin":false,"push":true}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"repositories":[{"id":2,"permissions":{"admin":true}}]}`)
	}))
	defer api.Close()
	client := HTTPClient{BaseURL: api.URL, Client: api.Client()}
	for _, test := range []struct {
		installation int64
		repository   string
		want         bool
	}{{77, "2", true}, {77, "1", false}, {77, "3", false}, {78, "2", false}} {
		got, err := client.AdministersInstalledRepo(context.Background(), "token", test.installation, test.repository)
		if err != nil || got != test.want {
			t.Errorf("installation %d repository %s: %t %v", test.installation, test.repository, got, err)
		}
	}
}
