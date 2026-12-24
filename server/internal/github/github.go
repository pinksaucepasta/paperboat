// Package github talks to GitHub for the control plane: OAuth code exchange and token refresh, the
// signed-in user and their repositories, creating and reading the config-sync repository and its
// files, and the CLI-initiated GitHub connect request that the user reviews and approves in the
// console. The Client interface keeps the API replaceable in tests.
package github

import (
	"context"

	"github.com/google/uuid"

	"database/sql"

	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v88/github"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

type OAuthToken struct {
	AccessToken      string
	RefreshToken     string
	Scopes           []string
	ExpiresAt        time.Time
	RefreshExpiresAt time.Time
}

type Client interface {
	ExchangeOAuthCode(context.Context, OAuthExchangeInput) (OAuthToken, error)
	RefreshOAuthToken(context.Context, OAuthRefreshInput) (OAuthToken, error)
	CurrentUser(context.Context, string) (GitHubUser, error)
	GetRepo(context.Context, string, string, string) (Repo, error)
	ListRepos(context.Context, string) ([]Repo, error)
	CreateRepo(context.Context, string, RepoCreateInput) (Repo, error)
	GetFile(context.Context, string, string, string, string, string) (File, error)
	PutFile(context.Context, string, string, string, PutFileInput) error
	// AppInstalled reports whether this GitHub App is installed on the account, and the account's login if GitHub names it.
	AppInstalled(ctx context.Context, token string, accountID int64) (installed bool, login string, err error)
}

type OAuthRefreshInput struct {
	RefreshToken string
	ClientID     string
	ClientSecret string
}

type OAuthExchangeInput struct {
	Code         string
	RedirectURI  string
	ClientID     string
	ClientSecret string
}

type GitHubUser struct {
	ID    int64
	Login string
}

type Repo struct {
	ID            string
	Owner         string
	Name          string
	DefaultBranch string
	CloneURL      string
	HTMLURL       string
	Private       bool
}

type RepoCreateInput struct {
	Name          string
	Private       bool
	AutoInit      bool
	DefaultBranch string
}

type PutFileInput struct {
	Path    string
	Message string
	Content []byte
	Branch  string
}

type File struct {
	Path string
	SHA  string
}

type ConfigRepo struct {
	ID            string `json:"id"`
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
	Private       bool   `json:"private"`
}

type Service struct {
	db     *db.DB
	audit  *audit.Writer
	client Client
	cfg    config.Config
	now    func() time.Time
	// scoper narrows the user token for machines; nil uses the HTTP client's endpoint.
	scoper RepositoryTokenScoper
	// app acts as the GitHub App itself, for the repositories teams connected; nil: not configured.
	app *AppTokens
}

func (s *Service) repositoryTokenScoper() RepositoryTokenScoper {
	if s.scoper != nil {
		return s.scoper
	}
	if client, ok := s.client.(HTTPClient); ok {
		return HTTPScopedTokens{BaseURL: client.BaseURL, ClientID: s.cfg.Secrets.GitHubClientID, ClientSecret: s.cfg.Secrets.GitHubClientSecret, Client: client.httpClient(), Now: s.now}
	}
	return nil
}

type RepositoryAccess struct {
	Token     string
	ExpiresAt time.Time
}

func NewService(store *db.DB, auditWriter *audit.Writer, client Client, cfg config.Config) *Service {
	return &Service{db: store, audit: auditWriter, client: client, cfg: cfg, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Service) DefaultCallbackURL() string {
	return strings.TrimRight(s.cfg.HTTP.PublicBaseURL, "/") + "/v1/github/oauth/callback"
}

func (s *Service) OAuthAuthorizeURL(state, redirectURI string) (string, error) {
	return s.oauthAuthorizeURL(state, redirectURI, "", false)
}

// oauthAuthorizeURL suggests an account to GitHub by its login. With selectAccount it asks for GitHub's account picker
// (prompt=select_account), so a person signed in to several GitHub accounts chooses which one to connect.
func (s *Service) oauthAuthorizeURL(state, redirectURI, login string, selectAccount bool) (string, error) {
	if strings.TrimSpace(s.cfg.Secrets.GitHubClientID) == "" {
		return "", ErrClientNotConfigured
	}
	if strings.TrimSpace(redirectURI) == "" {
		redirectURI = s.DefaultCallbackURL()
	}
	u, err := url.Parse(s.cfg.GitHub.OAuthAuthorizeURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("client_id", s.cfg.Secrets.GitHubClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	if scopes := s.requiredOAuthScopes(); len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	if login != "" {
		q.Set("login", login)
	}
	if selectAccount {
		q.Set("prompt", "select_account")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// ProvisionConfigRepo makes the person's private config repository on the GitHub account they connected first.
func (s *Service) ProvisionConfigRepo(ctx context.Context, userID, idempotencyKey string) (ConfigRepo, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		return ConfigRepo{}, ErrIdempotencyKeyRequired
	}
	accounts, err := s.db.Queries().ListGitHubAccounts(ctx, userID)
	if err != nil {
		return ConfigRepo{}, err
	}
	if len(accounts) == 0 {
		return ConfigRepo{}, ErrNotConnected
	}
	accountID := accounts[0].AccountID
	credential, err := s.accountToken(ctx, userID, accountID)
	if err != nil {
		return ConfigRepo{}, err
	}
	accessToken := credential.token
	if s.client == nil {
		return ConfigRepo{}, errors.New("github client is not configured")
	}
	repoName := s.cfg.GitHub.ConfigRepoName
	branch := s.cfg.GitHub.ConfigRepoBranch
	owner, err := s.requireApp(ctx, userID, accountID, credential)
	if err != nil {
		return ConfigRepo{}, err
	}
	if err := s.recordAttempt(ctx, userID, idempotencyKey, "started", owner, repoName, ""); err != nil {
		return ConfigRepo{}, err
	}
	repo, err := s.client.GetRepo(ctx, accessToken, owner, repoName)
	if errors.Is(err, ErrRepoNotFound) {
		repo, err = s.client.CreateRepo(ctx, accessToken, RepoCreateInput{Name: repoName, Private: true, AutoInit: true, DefaultBranch: branch})
	}
	if err != nil {
		state := "retryable_failed"
		if githubOutcomeUncertain(err) {
			state = "uncertain"
		}
		if attemptErr := s.recordAttempt(ctx, userID, idempotencyKey, state, owner, repoName, githubProvisioningErrorSummary(ctx, err)); attemptErr != nil {
			err = errors.Join(err, attemptErr)
		}
		return ConfigRepo{}, err
	}
	if !repo.Private {
		err := errors.New("github config repository is not private")
		if attemptErr := s.recordAttempt(ctx, userID, idempotencyKey, "failed", owner, repoName, githubProvisioningErrorSummary(ctx, err)); attemptErr != nil {
			err = errors.Join(err, attemptErr)
		}
		return ConfigRepo{}, err
	}
	if repo.DefaultBranch == "" {
		repo.DefaultBranch = branch
	}
	if err := s.initializeRepo(ctx, userID, accessToken, repo); err != nil {
		state := "retryable_failed"
		if githubOutcomeUncertain(err) {
			state = "uncertain"
		}
		if attemptErr := s.recordAttempt(ctx, userID, idempotencyKey, state, owner, repoName, githubProvisioningErrorSummary(ctx, err)); attemptErr != nil {
			err = errors.Join(err, attemptErr)
		}
		return ConfigRepo{}, err
	}
	if err := s.storeRepo(ctx, userID, accountID, idempotencyKey, repo); err != nil {
		return ConfigRepo{}, err
	}
	return ConfigRepo(repo), nil
}

func githubOutcomeUncertain(err error) bool {
	var apiErr APIError
	return !errors.As(err, &apiErr) || apiErr.StatusCode >= http.StatusInternalServerError
}

// IssueUserRepositoryAccess issues a machine credential for one config
// repository: the owner's user token, of the GitHub account the repository was
// connected through, narrowed (POST /applications/{client_id}/
// token/scoped) to that repository and contents at the asked level (read for
// fetch, write for publish). The user token itself never leaves the server; if
// narrowing fails the request is refused, never answered with the full token.
func (s *Service) IssueUserRepositoryAccess(ctx context.Context, userID, providerAccountID, repositoryID, contentsPermission string) (RepositoryAccess, error) {
	if contentsPermission != "read" && contentsPermission != "write" {
		return RepositoryAccess{}, ErrRepositoryAccessUnavailable
	}
	numericID, parseErr := strconv.ParseInt(repositoryID, 10, 64)
	if parseErr != nil || numericID <= 0 {
		return RepositoryAccess{}, ErrRepoNotFound
	}
	scoper := s.repositoryTokenScoper()
	if scoper == nil {
		return RepositoryAccess{}, ErrRepositoryAccessUnavailable
	}
	accountID, parseErr := strconv.ParseInt(providerAccountID, 10, 64)
	if parseErr != nil {
		return RepositoryAccess{}, errors.Join(ErrRepositoryUnreachable, ErrNotConnected)
	}
	// Refreshes an expiring user token first.
	credential, err := s.accountToken(ctx, userID, accountID)
	token, providerExpiry := credential.token, credential.expiresAt
	if err != nil {
		// No stored connection, a refresh GitHub refused, or a token missing required scopes: only reconnecting helps.
		if errors.Is(err, ErrNotConnected) || errors.Is(err, ErrMissingScopes) {
			return RepositoryAccess{}, errors.Join(ErrRepositoryUnreachable, err)
		}
		return RepositoryAccess{}, err
	}
	repository, err := s.repositoryByID(ctx, token, repositoryID)
	if err != nil {
		// GET /repositories/{id} with the owner's current user token answered 404 (normalizeGitHubError maps only 404
		// to ErrRepoNotFound): the repository was deleted, or neither the user nor the App installation reaches it any
		// more; GitHub answers 404, not 403, for a private repository the caller cannot see. That is final until the
		// owner reconnects or picks another repository. A 401/403/5xx here stays retryable: it can be a token that
		// expired in flight, a rate limit or an outage.
		if errors.Is(err, ErrRepoNotFound) {
			return RepositoryAccess{}, errors.Join(ErrRepositoryUnreachable, err)
		}
		return RepositoryAccess{}, err
	}
	if !repository.Private || repository.CloneURL == "" || repository.DefaultBranch == "" || repository.Owner == "" || repository.Name == "" {
		// Made public (config repositories must stay private) or no longer a usable repository.
		return RepositoryAccess{}, errors.Join(ErrRepositoryUnreachable, ErrRepoNotFound)
	}
	scoped, expiresAt, err := scoper.ScopeRepositoryToken(ctx, token, repository.Owner, repository.Name, numericID, contentsPermission)
	if err != nil {
		return RepositoryAccess{}, err
	}
	if scoped == "" || scoped == token {
		return RepositoryAccess{}, ErrRepositoryAccessUnavailable
	}
	if limit := s.now().UTC().Add(15 * time.Minute); expiresAt.After(limit) {
		expiresAt = limit
	}
	if !providerExpiry.IsZero() && providerExpiry.Before(expiresAt) {
		expiresAt = providerExpiry
	}
	return RepositoryAccess{Token: scoped, ExpiresAt: expiresAt}, nil
}

// GitHub App user access tokens are authorized by the App's configured
// permissions and do not carry classic OAuth scopes. Classic OAuth
// integrations still require the configured scopes.
func (s *Service) requiredOAuthScopes() []string {
	if strings.TrimSpace(s.cfg.GitHub.AppID) != "" {
		return nil
	}
	return s.cfg.GitHub.OAuthScopes
}

func (s *Service) initializeRepo(ctx context.Context, _ string, token string, repo Repo) error {
	files := map[string][]byte{
		".pbinclude":                      {},
		".paperboat/preview-url-skill.md": []byte("# Preview URLs\n\nWhen an app starts on localhost inside a Paperboat VM, surface the Paperboat preview URL instead of a raw localhost URL.\n"),
		".paperboat/config-sync.json":     []byte("{\n  \"schema_version\": 2,\n  \"revision\": \"2\"\n}\n"),
	}
	for path, content := range files {
		if _, err := s.client.GetFile(ctx, token, repo.Owner, repo.Name, path, repo.DefaultBranch); err == nil {
			continue
		} else if !errors.Is(err, ErrFileNotFound) {
			return err
		}
		if err := s.client.PutFile(ctx, token, repo.Owner, repo.Name, PutFileInput{
			Path: path, Message: "Initialize Paperboat config", Content: content, Branch: repo.DefaultBranch,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) recordAttempt(ctx context.Context, userID, idempotencyKey, state, owner, name, lastErr string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return tx.Queries().UpsertGitHubProvisioningAttempt(ctx, dbsqlc.UpsertGitHubProvisioningAttemptParams{UserID: userID, IdempotencyKey: idempotencyKey, State: state, RepoOwner: owner, RepoName: name, LastError: lastErr})
	})
}

func githubProvisioningErrorSummary(ctx context.Context, err error) string {
	fault := supportreport.ProjectFault(ctx, "paperboat-server", "provider_github", "provider_call", "github_connection_unavailable", err)
	parts := []string{"cause=" + fault.Cause, "error_type=" + fault.ErrorType}
	if fault.HTTPStatus != 0 {
		parts = append(parts, "http_status="+strconv.Itoa(fault.HTTPStatus))
	}
	if fault.Errno != 0 {
		parts = append(parts, "errno="+strconv.Itoa(fault.Errno))
	}
	if len(fault.ErrorChain) > 0 {
		chain := fault.ErrorChain
		if len(chain) > 2 {
			chain = chain[:2]
		}
		parts = append(parts, "error_chain="+strings.Join(chain, ","))
	}
	return strings.Join(parts, " ")
}

func (s *Service) storeRepo(ctx context.Context, userID string, accountID int64, idempotencyKey string, repo Repo) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		repositoryID, err := q.UpsertGitHubConfigRepository(ctx, dbsqlc.UpsertGitHubConfigRepositoryParams{ID: newID("repository"), UserID: userID, ProviderRepoID: repo.ID, AccountID: accountText(accountID), DisplayName: repo.Owner + "/" + repo.Name, DefaultBranch: sql.NullString{String: repo.DefaultBranch, Valid: true}, CloneUrl: sql.NullString{String: repo.CloneURL, Valid: true}, AuthorizationRef: sql.NullString{String: "github-user:" + userID, Valid: true}})
		if err != nil {
			return err
		}
		if err := q.MarkGitHubProvisioningSucceeded(ctx, dbsqlc.MarkGitHubProvisioningSucceededParams{UserID: userID, IdempotencyKey: idempotencyKey}); err != nil {
			return err
		}
		if err := publishAccountConfigMachines(ctx, tx, userID, accountID); err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{
			ActorUserID: userID, ActorType: audit.ActorUser, EventType: "config.repository_created",
			ResourceType: "config_repository", ResourceID: repositoryID,
			IdempotencyKey: "config.repository_created:" + userID + ":" + repo.Owner + "/" + repo.Name,
			Metadata:       map[string]any{"provider": "github", "private": repo.Private, "default_branch": repo.DefaultBranch},
		})
	})
}

// publishAccountConfigMachines moves the config topic of every machine whose live assignment syncs with a repository
// userID connected through this GitHub account. A machine told repository_unreachable waits for that topic (parked supervisor, held engine) and
// "Reconnect GitHub" is what it was told to do: without this it found out only at its next fallback, up to 30 min.
func publishAccountConfigMachines(ctx context.Context, tx *db.Tx, userID string, accountID int64) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT a.machine_id FROM paperboat.control_config_assignments a
  JOIN paperboat.control_config_repositories r ON r.id = a.repository_id OR r.id = a.push_repository_id
  WHERE r.owner_user_id = $1 AND r.provider = 'github' AND r.provider_account_id = $2 AND a.revoked_at IS NULL`, userID, accountText(accountID))
	if err != nil {
		return err
	}
	machineIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(machineIDs, 1024) { // machineevents.Publish takes at most 1024 machines per call
		if err := machineevents.Publish(ctx, tx, chunk, machineevents.TopicConfig); err != nil {
			return err
		}
	}
	return nil
}

type HTTPClient struct {
	BaseURL  string
	TokenURL string
	Client   *http.Client
}

func (c HTTPClient) ExchangeOAuthCode(ctx context.Context, input OAuthExchangeInput) (token OAuthToken, retErr error) {
	form := url.Values{}
	form.Set("client_id", input.ClientID)
	form.Set("client_secret", input.ClientSecret)
	form.Set("code", input.Code)
	form.Set("redirect_uri", input.RedirectURI)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthToken{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.httpClient().Do(req)
	if err != nil {
		return OAuthToken{}, err
	}
	defer func() {
		if closeErr := res.Body.Close(); closeErr != nil {
			retErr = errors.Join(retErr, closeErr)
		}
	}()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return OAuthToken{}, APIError{StatusCode: res.StatusCode}
	}
	var body struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		Scope            string `json:"scope"`
		ExpiresIn        int64  `json:"expires_in"`
		RefreshExpiresIn int64  `json:"refresh_token_expires_in"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return OAuthToken{}, err
	}
	token = OAuthToken{AccessToken: body.AccessToken, RefreshToken: body.RefreshToken, Scopes: splitScopes(body.Scope)}
	if body.ExpiresIn > 0 {
		token.ExpiresAt = time.Now().UTC().Add(time.Duration(body.ExpiresIn) * time.Second)
	}
	if body.RefreshExpiresIn > 0 && body.RefreshExpiresIn <= 31536000 {
		token.RefreshExpiresAt = time.Now().UTC().Add(time.Duration(body.RefreshExpiresIn) * time.Second)
	}
	return token, nil
}

func (c HTTPClient) CurrentUser(ctx context.Context, token string) (GitHubUser, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return GitHubUser{}, err
	}
	user, _, err := client.Users.Get(ctx, "")
	if err != nil {
		return GitHubUser{}, normalizeGitHubOAuthError(err)
	}
	return GitHubUser{ID: user.GetID(), Login: user.GetLogin()}, nil
}

func (c HTTPClient) GetRepo(ctx context.Context, token, owner, name string) (Repo, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return Repo{}, err
	}
	repository, _, err := client.Repositories.Get(ctx, owner, name)
	if err != nil {
		return Repo{}, normalizeGitHubError(err)
	}
	return repoFromSDK(repository), nil
}

func (c HTTPClient) ListRepos(ctx context.Context, token string) ([]Repo, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return nil, err
	}
	repos := make([]Repo, 0, 100)
	for page := 1; ; page++ {
		items, response, err := client.Repositories.ListByAuthenticatedUser(ctx, &gh.RepositoryListByAuthenticatedUserOptions{
			Affiliation: "owner,collaborator,organization_member",
			Sort:        "updated",
			ListOptions: gh.ListOptions{Page: page, PerPage: 100},
		})
		if err != nil {
			return nil, normalizeGitHubError(err)
		}
		for _, item := range items {
			repos = append(repos, repoFromSDK(item))
		}
		if response == nil || response.NextPage == 0 {
			break
		}
	}
	return repos, nil
}

// AppInstalled looks for the account among the App's installations a user token can see
// (GET /user/installations lists only the token's App). A suspended installation grants nothing.
func (c HTTPClient) AppInstalled(ctx context.Context, token string, accountID int64) (bool, string, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return false, "", err
	}
	options := &gh.ListOptions{Page: 1, PerPage: 100}
	// Bounded: the account's own installation is among the first thousand.
	for range 10 {
		items, response, err := client.Apps.ListUserInstallations(ctx, options)
		if err != nil {
			return false, "", normalizeGitHubError(err)
		}
		for _, item := range items {
			if account := item.GetAccount(); account.GetID() == accountID {
				return item.SuspendedAt == nil, account.GetLogin(), nil
			}
		}
		if response == nil || response.NextPage == 0 {
			break
		}
		options.Page = response.NextPage
	}
	return false, "", nil
}

func (c HTTPClient) CreateRepo(ctx context.Context, token string, input RepoCreateInput) (Repo, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return Repo{}, err
	}
	repository, _, err := client.Repositories.Create(ctx, "", &gh.Repository{
		Name:          gh.Ptr(input.Name),
		Private:       gh.Ptr(input.Private),
		AutoInit:      gh.Ptr(input.AutoInit),
		DefaultBranch: gh.Ptr(input.DefaultBranch),
	})
	if err != nil {
		return Repo{}, normalizeGitHubError(err)
	}
	repo := repoFromSDK(repository)
	if repo.DefaultBranch == "" {
		repo.DefaultBranch = input.DefaultBranch
	}
	return repo, nil
}

func (c HTTPClient) GetFile(ctx context.Context, token, owner, name, path, branch string) (File, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return File{}, err
	}
	options := &gh.RepositoryContentGetOptions{Ref: branch}
	content, directory, _, err := client.Repositories.GetContents(ctx, owner, name, path, options)
	if err != nil {
		err = normalizeGitHubError(err)
		if errors.Is(err, ErrRepoNotFound) {
			return File{}, ErrFileNotFound
		}
		return File{}, err
	}
	if content == nil || len(directory) != 0 || (content.GetType() != "" && content.GetType() != "file") {
		return File{}, fmt.Errorf("github path %q exists but is not a file", path)
	}
	return File{Path: content.GetPath(), SHA: content.GetSHA()}, nil
}

func (c HTTPClient) PutFile(ctx context.Context, token, owner, name string, input PutFileInput) error {
	client, err := c.sdkClient(token)
	if err != nil {
		return err
	}
	_, _, err = client.Repositories.CreateFile(ctx, owner, name, input.Path, &gh.RepositoryContentFileOptions{
		Message: gh.Ptr(input.Message),
		Content: input.Content,
		Branch:  gh.Ptr(input.Branch),
	})
	err = normalizeGitHubError(err)
	if isAlreadyExistsValidation(err) {
		return nil
	}
	return err
}

func (c HTTPClient) sdkClient(token string) (*gh.Client, error) {
	options := []gh.ClientOptionsFunc{gh.WithHTTPClient(c.httpClient())}
	if token != "" {
		options = append(options, gh.WithAuthToken(token))
	}
	if strings.TrimSpace(c.BaseURL) != "" && strings.TrimRight(c.BaseURL, "/") != "https://api.github.com" {
		base, err := url.Parse(strings.TrimRight(c.BaseURL, "/") + "/")
		if err != nil || base.Scheme == "" || base.Host == "" {
			return nil, errors.New("github API base URL is invalid")
		}
		baseURL := base.String()
		options = append(options, gh.WithURLs(&baseURL, &baseURL))
	}
	client, err := gh.NewClient(options...)
	if err != nil {
		return nil, fmt.Errorf("create github client: %w", err)
	}
	return client, nil
}

func repoFromSDK(repository *gh.Repository) Repo {
	if repository == nil {
		return Repo{}
	}
	id := ""
	if repository.ID != nil {
		id = strconv.FormatInt(repository.GetID(), 10)
	}
	return Repo{
		ID: id, Owner: repository.GetOwner().GetLogin(), Name: repository.GetName(),
		DefaultBranch: repository.GetDefaultBranch(), CloneURL: repository.GetCloneURL(),
		HTMLURL: repository.GetHTMLURL(), Private: repository.GetPrivate(),
	}
}

func normalizeGitHubError(err error) error {
	if err == nil {
		return nil
	}
	var response *gh.ErrorResponse
	if !errors.As(err, &response) || response.Response == nil {
		return err
	}
	if response.Response.StatusCode == http.StatusNotFound {
		return ErrRepoNotFound
	}
	details := make([]APIErrorDetail, 0, len(response.Errors))
	for _, detail := range response.Errors {
		details = append(details, APIErrorDetail{
			Resource: detail.Resource, Field: detail.Field, Code: detail.Code, Message: detail.Message,
		})
	}
	return APIError{StatusCode: response.Response.StatusCode, Message: response.Message, Errors: details}
}

func normalizeGitHubOAuthError(err error) error {
	if err == nil {
		return nil
	}
	response, ok := err.(*gh.ErrorResponse)
	if !ok || response == nil || response.Response == nil {
		return err
	}
	return APIError{StatusCode: response.Response.StatusCode, Cause: err}
}

type APIError struct {
	StatusCode int
	Message    string
	Errors     []APIErrorDetail
	Cause      error
}

func (e APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("github api request failed: status %d", e.StatusCode)
	}
	return fmt.Sprintf("github api request failed: status %d: %s", e.StatusCode, e.Message)
}

func (e APIError) DiagnosticStatus() int { return e.StatusCode }

func (e APIError) Unwrap() error { return e.Cause }

// credentialRefused: GitHub refuses the stored user token itself: 401 (bad credentials: revoked grant, deleted
// account), or a 403 that says the account is suspended. Other 403s (an org's SSO or IP policy, a secondary rate
// limit go-github did not recognize, a proxy) are not the connection's fault, so they never ask for a reconnect.
func credentialRefused(err error) bool {
	var apiErr APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusUnauthorized ||
		apiErr.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(apiErr.Message), "suspend")
}

func (e APIError) OAuthCredentialRejected() bool {
	if e.StatusCode != http.StatusBadRequest && e.StatusCode != http.StatusUnauthorized {
		return false
	}
	if e.Cause == nil {
		return true
	}
	_, directProviderResponse := e.Cause.(*gh.ErrorResponse)
	return directProviderResponse
}

type APIErrorDetail struct {
	Resource string `json:"resource"`
	Field    string `json:"field"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

func isAlreadyExistsValidation(err error) bool {
	var apiErr APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	for _, detail := range apiErr.Errors {
		if detail.Code == "already_exists" {
			return true
		}
	}
	return false
}

func (c HTTPClient) httpClient() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return serverdiagnostics.DefaultProviderClient("github")
}

func (f *FakeClient) AppInstalled(context.Context, string, int64) (bool, string, error) {
	if f.InstalledErr != nil {
		return false, "", f.InstalledErr
	}
	return !f.NotInstalled, f.User.Login, nil
}

func (f *FakeClient) ExchangeOAuthCode(_ context.Context, input OAuthExchangeInput) (OAuthToken, error) {
	if f.ExchangeErr != nil {
		return OAuthToken{}, f.ExchangeErr
	}
	if strings.TrimSpace(input.Code) == "" {
		return OAuthToken{}, errors.New("github oauth code is required")
	}
	if f.Token.AccessToken != "" {
		return f.Token, nil
	}
	return OAuthToken{AccessToken: "fake-gh-token", Scopes: []string{"repo"}}, nil
}

func (f *FakeClient) RefreshOAuthToken(context.Context, OAuthRefreshInput) (OAuthToken, error) {
	return f.Token, f.ExchangeErr
}

func (f *FakeClient) CurrentUser(context.Context, string) (GitHubUser, error) {
	user := f.User
	if user.ID == 0 {
		user.ID = 1001
	}
	if user.Login == "" {
		user.Login = "paperboat-test-user"
	}
	return user, nil
}

func (f *FakeClient) GetRepo(_ context.Context, _, owner, name string) (Repo, error) {
	if f.Repos == nil {
		f.Repos = map[string]Repo{}
	}
	repo, ok := f.Repos[owner+"/"+name]
	if !ok {
		return Repo{}, ErrRepoNotFound
	}
	return repo, nil
}

func (f *FakeClient) ListRepos(context.Context, string) ([]Repo, error) {
	repos := make([]Repo, 0, len(f.Repos))
	for _, repo := range f.Repos {
		repos = append(repos, repo)
	}
	slices.SortFunc(repos, func(a, b Repo) int {
		return strings.Compare(a.Owner+"/"+a.Name, b.Owner+"/"+b.Name)
	})
	return repos, nil
}

func (f *FakeClient) CreateRepo(_ context.Context, _ string, input RepoCreateInput) (Repo, error) {
	if f.CreateErr != nil {
		return Repo{}, f.CreateErr
	}
	if f.Repos == nil {
		f.Repos = map[string]Repo{}
	}
	f.Created++
	owner := f.User.Login
	if owner == "" {
		owner = "paperboat-test-user"
	}
	repo := Repo{ID: "fake-repo-id", Owner: owner, Name: input.Name, DefaultBranch: input.DefaultBranch, CloneURL: "https://github.com/" + owner + "/" + input.Name + ".git", HTMLURL: "https://github.com/" + owner + "/" + input.Name, Private: input.Private}
	f.Repos[owner+"/"+input.Name] = repo
	return repo, nil
}

func (f *FakeClient) GetFile(_ context.Context, _, owner, name, path, _ string) (File, error) {
	key := owner + "/" + name + "/" + path
	for _, existing := range f.PutFiles {
		if existing == key {
			return File{Path: path, SHA: "fake-sha"}, nil
		}
	}
	return File{}, ErrFileNotFound
}

func (f *FakeClient) PutFile(_ context.Context, _, owner, name string, input PutFileInput) error {
	f.PutFiles = append(f.PutFiles, owner+"/"+name+"/"+input.Path)
	return nil
}

func missingScopes(have, required []string) []string {
	var missing []string
	for _, scope := range required {
		scope = strings.TrimSpace(scope)
		if scope != "" && !slices.Contains(have, scope) {
			missing = append(missing, scope)
		}
	}
	return missing
}

func splitScopes(raw string) []string {
	raw = strings.ReplaceAll(raw, ",", " ")
	fields := strings.Fields(raw)
	if fields == nil {
		return []string{}
	}
	return fields
}

func newID(prefix string) string { return prefix + "_" + uuid.NewString() }

var (
	ErrClientNotConfigured         = errors.New("github client is not configured")
	ErrNotConnected                = errors.New("github connection required")
	ErrMissingScopes               = errors.New("github oauth token is missing required scopes")
	ErrIdentityLinkedToAnotherUser = errors.New("github identity is already linked to another user")
	ErrRepoNotFound                = errors.New("github repository not found")
	ErrRepoNotPrivate              = errors.New("github repository is not private")
	ErrFileNotFound                = errors.New("github file not found")
	ErrIdempotencyKeyRequired      = errors.New("idempotency key is required")
	ErrRepositoryAccessUnavailable = errors.New("repository-scoped access is unavailable")
	ErrAppNotInstalled             = errors.New("github app is not installed on the account")
	// ErrRepositoryUnreachable marks a repository-access refusal no retry can fix: the owner must reconnect GitHub or
	// pick another repository. See IssueUserRepositoryAccess for exactly which answers carry it.
	ErrRepositoryUnreachable = errors.New("github repository is gone or the owner's GitHub authorization no longer reaches it")
)

// AppNotInstalledError is ErrAppNotInstalled with the console page where connecting installs the App.
type AppNotInstalledError struct{ ConnectAt string }

func (AppNotInstalledError) Error() string { return ErrAppNotInstalled.Error() }
func (AppNotInstalledError) Unwrap() error { return ErrAppNotInstalled }

// avatarURL is the account's public avatar on the configured GitHub web host.
func (s *Service) avatarURL(login string) string {
	if login == "" {
		return ""
	}
	authorize, err := url.Parse(s.cfg.GitHub.OAuthAuthorizeURL)
	if err != nil || authorize.Scheme == "" || authorize.Host == "" {
		return ""
	}
	return authorize.Scheme + "://" + authorize.Host + "/" + url.PathEscape(login) + ".png"
}

type FakeClient struct {
	Token       OAuthToken
	User        GitHubUser
	Repos       map[string]Repo
	Created     int
	PutFiles    []string
	ExchangeErr error
	CreateErr   error
	// NotInstalled: the App is missing from the account.
	NotInstalled bool
	// InstalledErr is what GitHub answers the installation check with (e.g. 403 for a suspended account).
	InstalledErr error
}
