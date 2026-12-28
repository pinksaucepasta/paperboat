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
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v88/github"
)

var (
	// ErrTeamConnectionsUnavailable: this server has no GitHub App key, so it cannot act as the App.
	ErrTeamConnectionsUnavailable = errors.New("team GitHub connections are not configured")
	// ErrRepositoryAdminRequired: GitHub does not say that this person administers the repository.
	ErrRepositoryAdminRequired = errors.New("the person is not an admin of the github repository")
)

// AppTokens makes tokens of the GitHub App's installations: for one repository, to read its contents, made for each
// request and kept nowhere. They are how a team's machines read a repository the team connected, whoever connected it.
type AppTokens struct {
	api   HTTPScopedTokens // its transport and error mapping
	appID string
	key   *rsa.PrivateKey
}

// NewAppTokens parses the App's private key (PKCS#1 or PKCS#8 PEM).
func NewAppTokens(baseURL, appID, privateKeyPEM string, client *http.Client) (*AppTokens, error) {
	if appID = strings.TrimSpace(appID); appID == "" {
		return nil, errors.New("github app id is required")
	}
	block, _ := pem.Decode([]byte(privateKeyPEM))
	if block == nil {
		return nil, errors.New("github app private key is not PEM")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("github app private key is invalid")
		}
		var ok bool
		if key, ok = parsed.(*rsa.PrivateKey); !ok {
			return nil, errors.New("github app private key is not RSA")
		}
	}
	return &AppTokens{api: HTTPScopedTokens{BaseURL: baseURL, Client: client}, appID: appID, key: key}, nil
}

// jwt proves to GitHub that a request is the App's.
func (a *AppTokens) jwt() (string, error) {
	now := a.api.now()
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": a.appID})
	if err != nil {
		return "", err
	}
	signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// call is one request as the App. ErrRepositoryUnreachable is GitHub's final answer: the App was uninstalled or
// suspended there, or no longer covers the repository. A refused key or a rate limit is not.
func (a *AppTokens) call(ctx context.Context, method, path string, body, out any) error {
	token, err := a.jwt()
	if err != nil {
		return unavailable("signing the github app request failed")
	}
	err = a.api.call(ctx, method, path, false, token, body, out)
	var status githubStatus
	if !errors.As(err, &status) {
		return err
	}
	if status == http.StatusNotFound || status == http.StatusUnprocessableEntity || status == http.StatusForbidden && strings.Contains(err.Error(), "suspended") {
		return errors.Join(ErrRepositoryUnreachable, err)
	}
	return fmt.Errorf("%w: github refused the app: %w", ErrRepositoryAccessUnavailable, status)
}

// installation is the App's installation that covers the repository.
func (a *AppTokens) installation(ctx context.Context, owner, name string) (int64, error) {
	var found struct {
		ID int64 `json:"id"`
	}
	if err := a.call(ctx, http.MethodGet, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name)+"/installation", nil, &found); err != nil {
		return 0, err
	}
	if found.ID <= 0 {
		return 0, unavailable("github named no installation")
	}
	return found.ID, nil
}

// readToken makes a token that reads the contents of this one repository, and refuses anything broader.
func (a *AppTokens) readToken(ctx context.Context, installationID, repositoryID int64) (RepositoryAccess, error) {
	request := map[string]any{"repository_ids": []int64{repositoryID}, "permissions": map[string]string{"contents": "read"}}
	var issued struct {
		Token        string            `json:"token"`
		ExpiresAt    time.Time         `json:"expires_at"`
		Permissions  map[string]string `json:"permissions"`
		Repositories []struct {
			ID      int64 `json:"id"`
			Private bool  `json:"private"`
		} `json:"repositories"`
	}
	if err := a.call(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(installationID, 10)+"/access_tokens", request, &issued); err != nil {
		return RepositoryAccess{}, err
	}
	if issued.Token == "" || len(issued.Token) > 4096 || !issued.ExpiresAt.After(a.api.now()) || !permissionsExactly(issued.Permissions, "read") ||
		len(issued.Repositories) != 1 || issued.Repositories[0].ID != repositoryID {
		return RepositoryAccess{}, unavailable("github's installation token is not for reading this one repository")
	}
	if !issued.Repositories[0].Private { // config repositories stay private
		return RepositoryAccess{}, errors.Join(ErrRepositoryUnreachable, ErrRepoNotPrivate)
	}
	expiresAt := issued.ExpiresAt.UTC()
	if limit := a.api.now().Add(15 * time.Minute); expiresAt.After(limit) {
		expiresAt = limit
	}
	return RepositoryAccess{Token: issued.Token, ExpiresAt: expiresAt}, nil
}

// SetAppTokens lets teams connect repositories of their own; without it they cannot.
func (s *Service) SetAppTokens(app *AppTokens) { s.app = app }

// TeamRepository is a repository a person may give their team, and the installation that reads it.
type TeamRepository struct {
	Repo
	InstallationID int64
}

// installationReader asks GitHub, with the person's own token, what they may do in a repository of an installation.
type installationReader interface {
	AdministersInstalledRepo(ctx context.Context, token string, installationID int64, repositoryID string) (bool, error)
}

// TeamRepository checks with GitHub that userID may give this repository to a team: one of their own accounts reaches
// it, GitHub names the App's installation that covers it, lists the repository for that account in that installation,
// and says it administers it. No installation id from a browser is trusted. It then reads the repository once as the App.
func (s *Service) TeamRepository(ctx context.Context, userID, repositoryID string) (TeamRepository, error) {
	s, err := s.current(ctx)
	if err != nil {
		return TeamRepository{}, err
	}
	reader, ok := s.client.(installationReader)
	if s.app == nil || !ok {
		return TeamRepository{}, ErrTeamConnectionsUnavailable
	}
	reached, err := s.reachRepository(ctx, userID, repositoryID)
	if err != nil {
		return TeamRepository{}, err
	}
	repository := reached[0].Repo
	installation, err := s.app.installation(ctx, repository.Owner, repository.Name)
	if errors.Is(err, ErrRepositoryUnreachable) {
		return TeamRepository{}, AppNotInstalledError{ConnectAt: s.ConsoleOrigin() + "/config"}
	}
	if err != nil {
		return TeamRepository{}, err
	}
	administers, failure := false, ErrRepositoryAdminRequired
	for _, through := range reached {
		if administers, err = reader.AdministersInstalledRepo(ctx, through.credential.token, installation, repository.ID); err != nil {
			failure = err
		}
		if administers {
			break
		}
	}
	if !administers {
		return TeamRepository{}, failure
	}
	if _, err := s.IssueTeamRepositoryAccess(ctx, installation, repository.ID); err != nil {
		return TeamRepository{}, err
	}
	return TeamRepository{Repo: repository, InstallationID: installation}, nil
}

// IssueTeamRepositoryAccess makes a machine's credential for one repository a team connected.
func (s *Service) IssueTeamRepositoryAccess(ctx context.Context, installationID int64, repositoryID string) (RepositoryAccess, error) {
	s, err := s.current(ctx)
	if err != nil {
		return RepositoryAccess{}, err
	}
	id, err := strconv.ParseInt(repositoryID, 10, 64)
	if err != nil || id <= 0 || installationID <= 0 {
		return RepositoryAccess{}, ErrRepoNotFound
	}
	if s.app == nil {
		if s.cfg.GitHubTokens() { // connected while the server had an app: only an access token repairs it
			return RepositoryAccess{}, errors.Join(ErrRepositoryUnreachable, ErrTeamConnectionsUnavailable)
		}
		return RepositoryAccess{}, ErrTeamConnectionsUnavailable
	}
	return s.app.readToken(ctx, installationID, id)
}

// AdministersInstalledRepo reads GET /user/installations/{installation_id}/repositories: the repositories of the
// installation this person can access, each with their role in it.
func (c HTTPClient) AdministersInstalledRepo(ctx context.Context, token string, installationID int64, repositoryID string) (bool, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return false, err
	}
	options := &gh.ListOptions{Page: 1, PerPage: 100}
	for range 50 { // bounded: five thousand repositories
		page, response, err := client.Apps.ListUserRepos(ctx, installationID, options)
		if err != nil {
			err = normalizeGitHubError(err)
			if errors.Is(err, ErrRepoNotFound) { // not an installation of theirs
				return false, nil
			}
			return false, err
		}
		for _, item := range page.Repositories {
			if strconv.FormatInt(item.GetID(), 10) == repositoryID {
				return item.GetPermissions().GetAdmin(), nil
			}
		}
		if response == nil || response.NextPage == 0 {
			break
		}
		options.Page = response.NextPage
	}
	return false, nil
}
