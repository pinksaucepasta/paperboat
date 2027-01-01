package github

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

var (
	ErrAccountNotFound = errors.New("github account is not connected")
	ErrConnectionInUse = errors.New("a machine syncs with a repository of this github account")
	// errSignInChanged: connected with an access token before the server got its app, or through an app it no longer has.
	errSignInChanged = fmt.Errorf("%w: the server signs in to github another way now", ErrNotConnected)
)

// ConnectionInUseError is ErrConnectionInUse with the repository that keeps the account connected.
type ConnectionInUseError struct{ Repository string }

func (ConnectionInUseError) Error() string { return ErrConnectionInUse.Error() }
func (ConnectionInUseError) Unwrap() error { return ErrConnectionInUse }

// Account is one GitHub account a person connected. ID is GitHub's own number for it, which survives a rename.
type Account struct {
	ID              string    `json:"id"`
	Login           string    `json:"login"`
	AvatarURL       string    `json:"avatar_url,omitempty"`
	Scopes          []string  `json:"scopes"`
	MissingScopes   []string  `json:"missing_scopes"`
	LastValidatedAt time.Time `json:"last_validated_at"`
	// InstallRequired: the GitHub App is not installed on this account, so nothing can be listed or created there.
	InstallRequired bool `json:"install_required"`
	// ReconnectRequired: GitHub refuses the stored credential (the account was suspended or deleted, or the grant was
	// revoked or expired), so nothing syncs through this account until it is connected again.
	ReconnectRequired bool `json:"reconnect_required"`
	// SignInChanged says why, when the server's GitHub App was added or removed since.
	SignInChanged bool `json:"sign_in_changed,omitempty"`
}

// Status is the person's GitHub accounts, oldest first, and the config repository made for them.
type Status struct {
	Accounts              []Account `json:"accounts"`
	ConfigRepoProvisioned bool      `json:"config_repo_provisioned"`
	ConfigRepoOwner       string    `json:"config_repo_owner,omitempty"`
	ConfigRepoName        string    `json:"config_repo_name,omitempty"`
	ConfigRepoBranch      string    `json:"config_repo_branch,omitempty"`
	// TokenURL is GitHub's page for an access token, filled in: this server connects accounts with one. Empty with an app.
	TokenURL string `json:"token_url,omitempty"`
	// TeamTokenURL is the same page for a team's repository, to read it.
	TeamTokenURL string `json:"team_token_url,omitempty"`
}

// Connection is the account a finished connect added or renewed, among all of the person's accounts.
type Connection struct {
	Status
	ConnectedAccountID string `json:"connected_account_id"`
}

// accountCredential is one account's usable token.
type accountCredential struct {
	token     string
	login     string
	expiresAt time.Time
}

// forEachAccount asks GitHub about every account at once, so a slow one does not add to the others.
func forEachAccount[T any](accounts []dbsqlc.ListGitHubAccountsRow, ask func(dbsqlc.ListGitHubAccountsRow) T) []T {
	answers := make([]T, len(accounts))
	var wait sync.WaitGroup
	for i, account := range accounts {
		wait.Go(func() { answers[i] = ask(account) })
	}
	wait.Wait()
	return answers
}

func (s *Service) Status(ctx context.Context, userID string) (Status, error) {
	s, err := s.current(ctx)
	if err != nil {
		return Status{}, err
	}
	rows, err := s.db.Queries().ListGitHubAccounts(ctx, userID)
	if err != nil {
		return Status{}, err
	}
	status := Status{TokenURL: s.tokenURL(), TeamTokenURL: s.teamTokenURL(), Accounts: forEachAccount(rows, func(row dbsqlc.ListGitHubAccountsRow) Account {
		return s.checkAccount(ctx, userID, row)
	})}
	repo, err := s.db.Queries().GetGitHubConfigRepoStatus(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return status, nil
	}
	if err != nil {
		return Status{}, err
	}
	status.ConfigRepoOwner, status.ConfigRepoName, status.ConfigRepoBranch = repo.Owner, repo.Name, repo.DefaultBranch.String
	status.ConfigRepoProvisioned = true
	return status, nil
}

// checkAccount says what one account needs. GitHub being unreachable must not hide the account: listing its
// repositories reports that.
func (s *Service) checkAccount(ctx context.Context, userID string, row dbsqlc.ListGitHubAccountsRow) Account {
	account := Account{ID: accountText(row.AccountID), Login: row.Login, Scopes: nonNil(row.Scopes),
		MissingScopes: nonNil(missingScopes(row.Scopes, s.requiredOAuthScopes())), LastValidatedAt: row.LastValidatedAt}
	credential, err := s.accountToken(ctx, userID, row.AccountID)
	if err == nil {
		account.Login, err = s.requireApp(ctx, userID, row.AccountID, credential)
	}
	account.AvatarURL = s.avatarURL(account.Login)
	switch {
	case err == nil, errors.Is(err, ErrMissingScopes):
	case errors.Is(err, ErrAppNotInstalled):
		account.InstallRequired = true
	case connectionBroken(err):
		account.ReconnectRequired, account.SignInChanged = true, errors.Is(err, errSignInChanged)
	default:
		supportreport.ObserveFromContext(ctx, "paperboat-server", "provider_github", "provider_call", "github_connection_unavailable", err)
	}
	return account
}

// connectionBroken: only connecting the account again helps.
func connectionBroken(err error) bool {
	return errors.Is(err, ErrNotConnected) || credentialRefused(err)
}

// requireApp refuses, with AppNotInstalledError, when a GitHub App is configured and missing from the account. Without an
// app it only asks whether GitHub still accepts the person's access token. It returns the account's login as GitHub has
// it now, and keeps a changed one.
func (s *Service) requireApp(ctx context.Context, userID string, accountID int64, credential accountCredential) (string, error) {
	var installed bool
	var login string
	var err error
	switch {
	case s.cfg.GitHubTokens():
		var account GitHubUser
		account, err = s.client.CurrentUser(ctx, credential.token)
		installed, login = true, account.Login
	case strings.TrimSpace(s.cfg.GitHub.AppID) == "":
		return credential.login, nil
	default:
		installed, login, err = s.client.AppInstalled(ctx, credential.token, accountID)
	}
	if err != nil {
		return credential.login, err
	}
	if login == "" {
		login = credential.login
	}
	if login != credential.login {
		if err := s.db.Queries().RenameGitHubAccount(ctx, dbsqlc.RenameGitHubAccountParams{UserID: userID, AccountID: accountID, Login: login}); err != nil {
			return login, err
		}
	}
	if !installed {
		return login, AppNotInstalledError{ConnectAt: s.ConsoleOrigin() + "/config"}
	}
	return login, nil
}

// ConnectURL is where "Connect GitHub" sends the person. Without an account it adds one: GitHub's authorization, with
// its account picker once an account is connected, because GitHub would otherwise answer with that same one. With an
// account it finishes or repairs that one: the App's installation page when the App is missing there (it authorizes in
// the same step and returns the state), else GitHub's authorization for it.
func (s *Service) ConnectURL(ctx context.Context, userID, state, redirectURI, accountID string) (string, error) {
	s, err := s.current(ctx)
	if err != nil {
		return "", err
	}
	rows, err := s.db.Queries().ListGitHubAccounts(ctx, userID)
	if err != nil {
		return "", err
	}
	if accountID == "" {
		return s.oauthAuthorizeURL(state, redirectURI, "", len(rows) > 0)
	}
	for _, row := range rows {
		if accountText(row.AccountID) != accountID {
			continue
		}
		account := s.checkAccount(ctx, userID, row)
		if !account.InstallRequired {
			return s.oauthAuthorizeURL(state, redirectURI, account.Login, account.ReconnectRequired)
		}
		u, err := url.Parse(s.cfg.GitHub.OAuthAuthorizeURL)
		if err != nil {
			return "", err
		}
		u.Path = "/apps/" + s.cfg.GitHub.AppSlug + "/installations/new"
		u.RawQuery = url.Values{"state": {state}}.Encode()
		return u.String(), nil
	}
	return "", ErrAccountNotFound
}

func (s *Service) CompleteOAuth(ctx context.Context, userID, code, redirectURI string) (Connection, error) {
	return s.completeOAuth(ctx, userID, code, redirectURI, nil)
}

// completeOAuth adds the GitHub account behind the code, or renews it. Once it is stored, the returned connection names
// it even with an error.
func (s *Service) completeOAuth(ctx context.Context, userID, code, redirectURI string, guard func(context.Context, *db.Tx) error) (Connection, error) {
	s, err := s.current(ctx)
	if err != nil {
		return Connection{}, err
	}
	if s.client == nil {
		return Connection{}, ErrClientNotConfigured
	}
	token, err := s.client.ExchangeOAuthCode(ctx, OAuthExchangeInput{
		Code:         code,
		RedirectURI:  redirectURI,
		ClientID:     s.cfg.Secrets.GitHubClientID,
		ClientSecret: s.cfg.Secrets.GitHubClientSecret,
	})
	if err != nil {
		return Connection{}, err
	}
	if len(missingScopes(token.Scopes, s.requiredOAuthScopes())) > 0 {
		return Connection{}, ErrMissingScopes
	}
	account, err := s.client.CurrentUser(ctx, token.AccessToken)
	if err != nil {
		return Connection{}, err
	}
	if account.ID <= 0 || account.Login == "" {
		return Connection{}, errors.New("github named no account for the token")
	}
	if err := s.storeAccount(ctx, userID, account, token, guard); err != nil {
		return Connection{}, err
	}
	connection := Connection{Status: Status{Accounts: []Account{}}, ConnectedAccountID: accountText(account.ID)}
	// The first account gets the private config repository in the same step; a further one never does. A transient
	// GitHub failure must not fail the connection: the status says whether it was made, and it can be made later.
	provisionErr := s.provisionForFirstAccount(ctx, userID, account.ID)
	status, statusErr := s.Status(ctx, userID)
	if statusErr != nil {
		return connection, errors.Join(statusErr, provisionErr)
	}
	// A missing installation is the next step of connecting (Account.InstallRequired), not a fault.
	if provisionErr != nil && !errors.Is(provisionErr, ErrAppNotInstalled) {
		supportreport.ObserveFromContext(ctx, "paperboat-server", "provider_github", "provider_call", "github_connection_unavailable", provisionErr)
	}
	connection.Status = status
	return connection, nil
}

func (s *Service) storeAccount(ctx context.Context, userID string, account GitHubUser, token OAuthToken, guard func(context.Context, *db.Tx) error) error {
	accessCiphertext, err := secrets.Encrypt(s.cfg.Secrets.EncryptionKey, token.AccessToken)
	if err != nil {
		return err
	}
	var refreshCiphertext []byte
	if token.RefreshToken != "" {
		if refreshCiphertext, err = secrets.Encrypt(s.cfg.Secrets.EncryptionKey, token.RefreshToken); err != nil {
			return err
		}
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if guard != nil {
			if err := guard(ctx, tx); err != nil {
				return err
			}
		}
		stored, err := tx.Queries().UpsertGitHubAccount(ctx, dbsqlc.UpsertGitHubAccountParams{AccountID: account.ID, UserID: userID, Login: account.Login,
			TokenCiphertext: accessCiphertext, RefreshTokenCiphertext: refreshCiphertext, Scopes: nonNil(token.Scopes),
			ExpiresAt: nullTime(token.ExpiresAt), RefreshExpiresAt: nullTime(token.RefreshExpiresAt)})
		if err != nil {
			return err
		}
		if stored == 0 {
			return ErrIdentityLinkedToAnotherUser
		}
		if err := publishAccountConfigMachines(ctx, tx, userID, account.ID); err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{
			ActorUserID: userID, ActorType: audit.ActorUser, EventType: "github.connected",
			ResourceType: "user", ResourceID: userID, IdempotencyKey: "github.connected:" + userID + ":" + accountText(account.ID),
			Metadata: map[string]any{"provider": "github", "scopes": token.Scopes},
		})
	})
}

func (s *Service) provisionForFirstAccount(ctx context.Context, userID string, accountID int64) error {
	rows, err := s.db.Queries().ListGitHubAccounts(ctx, userID)
	if err != nil {
		return err
	}
	if len(rows) == 0 || rows[0].AccountID != accountID {
		return nil
	}
	// Whoever connects again and syncs already needs no other repository.
	_, err = s.db.Queries().GetGitHubAccountRepositoryInUse(ctx, dbsqlc.GetGitHubAccountRepositoryInUseParams{UserID: userID, AccountID: accountText(accountID)})
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = s.ProvisionConfigRepo(ctx, userID, "github.config_repo.connect:"+userID)
	return err
}

// Disconnect forgets one account's credentials and the repositories connected through it that no machine uses. While a
// machine syncs with one of them it refuses, naming it. The grant itself stays listed in the person's GitHub settings
// until they remove it there.
func (s *Service) Disconnect(ctx context.Context, userID, account string) (Status, error) {
	accountID, err := strconv.ParseInt(account, 10, 64)
	if err != nil || accountText(accountID) != account {
		return Status{}, ErrAccountNotFound
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		repository, err := q.GetGitHubAccountRepositoryInUse(ctx, dbsqlc.GetGitHubAccountRepositoryInUseParams{UserID: userID, AccountID: account})
		if err == nil {
			return ConnectionInUseError{Repository: repository}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		removed, err := q.DeleteGitHubAccount(ctx, dbsqlc.DeleteGitHubAccountParams{UserID: userID, AccountID: accountID})
		if err != nil {
			return err
		}
		if removed == 0 {
			return ErrAccountNotFound
		}
		if err := q.DisconnectGitHubAccountRepositories(ctx, dbsqlc.DisconnectGitHubAccountRepositoriesParams{UserID: userID, AccountID: account}); err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "github.disconnected", ResourceType: "user", ResourceID: userID})
	})
	if err != nil {
		return Status{}, err
	}
	return s.Status(ctx, userID)
}

// accountToken is the account's token, renewed first when it is about to expire.
func (s *Service) accountToken(ctx context.Context, userID string, accountID int64) (accountCredential, error) {
	row, err := s.db.Queries().GetGitHubAccountToken(ctx, dbsqlc.GetGitHubAccountTokenParams{UserID: userID, AccountID: accountID})
	if errors.Is(err, sql.ErrNoRows) {
		return accountCredential{}, ErrNotConnected
	}
	if err != nil {
		return accountCredential{}, err
	}
	if len(missingScopes(row.Scopes, s.requiredOAuthScopes())) > 0 {
		return accountCredential{}, ErrMissingScopes
	}
	token, err := secrets.Decrypt(s.cfg.Secrets.EncryptionKey, row.TokenCiphertext)
	if errors.Is(err, secrets.ErrDecrypt) {
		// Encrypted under a key that is no longer configured: a broken credential, not an outage. Connecting the
		// account again stores it under the current key.
		return accountCredential{}, ErrNotConnected
	}
	if err != nil {
		return accountCredential{}, err
	}
	// Connected before the operator added or removed the app: only the kind this server uses now is good, so an access
	// token is never narrowed and an app's token never handed out whole.
	if token == removedAppToken || strings.HasPrefix(token, accessTokenPrefix) != s.cfg.GitHubTokens() {
		return accountCredential{}, errSignInChanged
	}
	if row.ExpiresAt.Valid && !row.ExpiresAt.Time.After(s.now().UTC().Add(time.Minute)) {
		return s.refreshAccountToken(ctx, userID, accountID)
	}
	credential := accountCredential{token: token, login: row.Login}
	if row.ExpiresAt.Valid {
		credential.expiresAt = row.ExpiresAt.Time.UTC()
	}
	return credential, nil
}

// reachedRepository is a repository as one of the person's accounts sees it.
type reachedRepository struct {
	Repo
	accountID  int64
	credential accountCredential
	err        error
}

// reachRepository looks the repository up through every account. Those that see it come back with the owner's own
// account first; when none does, the error is one that is worth acting on, if any account had one.
func (s *Service) reachRepository(ctx context.Context, userID, externalRepositoryID string) ([]reachedRepository, error) {
	externalRepositoryID = strings.TrimSpace(externalRepositoryID)
	if externalRepositoryID == "" {
		return nil, ErrRepoNotFound
	}
	rows, err := s.db.Queries().ListGitHubAccounts(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotConnected
	}
	var reached []reachedRepository
	failure := ErrRepoNotFound
	for _, answer := range forEachAccount(rows, func(row dbsqlc.ListGitHubAccountsRow) (found reachedRepository) {
		found.accountID = row.AccountID
		if found.credential, found.err = s.accountToken(ctx, userID, row.AccountID); found.err == nil {
			found.Repo, found.err = s.repositoryByID(ctx, found.credential.token, externalRepositoryID)
		}
		if found.err == nil && (!found.Private || found.CloneURL == "" || found.DefaultBranch == "") {
			found.err = ErrRepoNotPrivate
		}
		return found
	}) {
		switch {
		case answer.err != nil:
			if errors.Is(failure, ErrRepoNotFound) {
				failure = answer.err
			}
		case strings.EqualFold(answer.Owner, answer.credential.login):
			reached = append([]reachedRepository{answer}, reached...)
		default:
			reached = append(reached, answer)
		}
	}
	if len(reached) == 0 {
		return nil, failure
	}
	return reached, nil
}

// ResolvePrivateRepository resolves an immutable provider repository ID through the person's current authorizations and
// returns the account to use it with. Coordinates supplied by callers are never trusted, and public or no-longer-
// accessible repositories are rejected.
func (s *Service) ResolvePrivateRepository(ctx context.Context, userID, externalRepositoryID string) (Repo, string, error) {
	s, err := s.current(ctx)
	if err != nil {
		return Repo{}, "", err
	}
	reached, err := s.reachRepository(ctx, userID, externalRepositoryID)
	if err != nil {
		return Repo{}, "", err
	}
	return reached[0].Repo, accountText(reached[0].accountID), nil
}

func accountText(accountID int64) string { return strconv.FormatInt(accountID, 10) }

func parseAccountID(text string) (int64, error) { return strconv.ParseInt(text, 10, 64) }

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func nullTime(value time.Time) sql.NullTime { return sql.NullTime{Time: value, Valid: !value.IsZero()} }
