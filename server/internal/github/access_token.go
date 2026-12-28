package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	gh "github.com/google/go-github/v88/github"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// On a server without a GitHub app a person connects GitHub with a fine-grained access token they made there
// (config.GitHubTokens). It is stored like an app's user token, and has nothing to renew it with.

var (
	ErrTokenClassic        = errors.New("classic github token")
	ErrTokenRefused        = errors.New("github does not accept the access token")
	ErrTokenNoRepositories = errors.New("the github access token reaches no private repository")
)

const accessTokenPrefix = "github_pat_"

var accessTokenShape = regexp.MustCompile(`^github_pat_[A-Za-z0-9_]{20,240}$`)

// NativeLinkProof names the pb request a connection answers, by its id and the token of its console link.
type NativeLinkProof struct{ ID, Token string }

// noTokenPermission is in GitHub's 403 for what a fine-grained token was not given.
const noTokenPermission = "personal access token"

// tokenURL is GitHub's page for a person's new fine-grained token, and teamTokenURL for a team's: filled in, on the
// configured GitHub web host; "" with an app.
func (s *Service) tokenURL() string {
	return s.tokenPage("Paperboat config sync", "Lets your machines sync your config repository.", "write")
}

func (s *Service) teamTokenURL() string {
	return s.tokenPage("Paperboat team config", "Lets the team's machines read its config repository.", "read")
}

// tokenPage asks for a token without an end; whoever's company forbids that chooses one on the page.
func (s *Service) tokenPage(name, description, contents string) string {
	host := s.webOrigin()
	if host == "" || !s.cfg.GitHubTokens() {
		return ""
	}
	return host + "/settings/personal-access-tokens/new?" + url.Values{
		"name": {name}, "description": {description}, "contents": {contents}, "expires_in": {"none"},
	}.Encode()
}

// cleanAccessToken refuses what is not a fine-grained token before GitHub is asked.
func cleanAccessToken(token string) (string, error) {
	token = strings.TrimSpace(token)
	if strings.HasPrefix(token, "ghp_") {
		return "", ErrTokenClassic
	}
	if !accessTokenShape.MatchString(token) {
		return "", ErrTokenRefused
	}
	return token, nil
}

// ConnectToken adds the GitHub account the access token belongs to, or replaces its token. With link it also completes
// that pb request, in the same transaction. No error holds the token.
func (s *Service) ConnectToken(ctx context.Context, userID, token string, link NativeLinkProof) (Connection, error) {
	s, err := s.current(ctx)
	if err != nil {
		return Connection{}, err
	}
	pager, ok := s.client.(repositoryPager)
	if !ok || !s.cfg.GitHubTokens() {
		return Connection{}, ErrClientNotConfigured
	}
	token, err = cleanAccessToken(token)
	if err != nil {
		return Connection{}, err
	}
	account, err := s.client.CurrentUser(ctx, token)
	if err != nil {
		return Connection{}, tokenRefusal(err)
	}
	if account.ID <= 0 || account.Login == "" {
		return Connection{}, errors.New("github named no account for the token")
	}
	if s.endsNow(account) {
		return Connection{}, ErrTokenRefused
	}
	repositories, _, err := pager.ListReposPage(ctx, token, 1, 1, true)
	if err != nil {
		return Connection{}, tokenRefusal(err)
	}
	if len(repositories) == 0 {
		return Connection{}, ErrTokenNoRepositories
	}
	var guard func(context.Context, *db.Tx) error
	if link != (NativeLinkProof{}) {
		guard = func(ctx context.Context, tx *db.Tx) error {
			if _, err := s.pendingNativeLink(ctx, tx, userID, link.ID, link.Token); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE paperboat.github_native_links SET state='completed' WHERE id=$1`, link.ID)
			return err
		}
	}
	if err := s.storeAccount(ctx, userID, account, OAuthToken{AccessToken: token, ExpiresAt: account.TokenExpiresAt}, guard); err != nil {
		return Connection{}, err
	}
	// No config repository is made: such a token reaches only the repositories the person chose.
	status, err := s.Status(ctx, userID)
	return Connection{Status: status, ConnectedAccountID: accountText(account.ID)}, err
}

// endsNow: the account's token has ended or does so within a minute.
func (s *Service) endsNow(account GitHubUser) bool {
	return !account.TokenExpiresAt.IsZero() && !account.TokenExpiresAt.After(s.now().UTC().Add(time.Minute))
}

// tokenRefusal keeps only GitHub's refusal of the token itself apart from an outage.
func tokenRefusal(err error) error {
	if credentialRefused(err) {
		return ErrTokenRefused
	}
	return err
}

// accessTokenEnded: GitHub answered that the access token may not do this. Nothing renews it, so it is final, unlike the
// 401 of an app's token that ran out on the way. Other 403s, such as a rate limit, stay retryable.
func accessTokenEnded(err error) bool {
	var refused APIError
	return credentialRefused(err) ||
		errors.As(err, &refused) && refused.StatusCode == http.StatusForbidden && strings.Contains(refused.Message, noTokenPermission)
}

// connectedRepository is a repository as the account it was connected through reaches it now, still private and usable.
func (s *Service) connectedRepository(ctx context.Context, userID string, accountID int64, repositoryID string) (Repo, accountCredential, error) {
	// Refreshes an expiring user token first.
	credential, err := s.accountToken(ctx, userID, accountID)
	if err != nil {
		// No stored connection, a refresh GitHub refused, or a token missing required scopes: only reconnecting helps.
		if errors.Is(err, ErrNotConnected) || errors.Is(err, ErrMissingScopes) {
			err = errors.Join(ErrRepositoryUnreachable, err)
		}
		return Repo{}, accountCredential{}, err
	}
	repository, err := s.repositoryByID(ctx, credential.token, repositoryID)
	if err != nil {
		// GET /repositories/{id} with the owner's current user token answered 404 (normalizeGitHubError maps only 404
		// to ErrRepoNotFound): the repository was deleted, or neither the user nor the App installation reaches it any
		// more; GitHub answers 404, not 403, for a private repository the caller cannot see. That is final until the
		// owner reconnects or picks another repository. A 401/403/5xx of an app's token stays retryable: it can be a
		// token that expired in flight, a rate limit or an outage.
		if errors.Is(err, ErrRepoNotFound) || s.cfg.GitHubTokens() && accessTokenEnded(err) {
			err = errors.Join(ErrRepositoryUnreachable, err)
		}
		return Repo{}, accountCredential{}, err
	}
	if !repository.Private || repository.CloneURL == "" || repository.DefaultBranch == "" || repository.Owner == "" || repository.Name == "" {
		// Made public (config repositories must stay private) or no longer a usable repository.
		return Repo{}, accountCredential{}, errors.Join(ErrRepositoryUnreachable, ErrRepoNotFound)
	}
	return repository, credential, nil
}

// RepositoryFile is one file at a branch's newest commit. Commit is empty while the branch has none, and Content while
// the file does not exist.
type RepositoryFile struct{ Commit, Content string }

type repositoryFileReader interface {
	ReadBranchFile(ctx context.Context, token, owner, name, branch, path string) (RepositoryFile, error)
}

// ReadRepositoryFile reads one file of a connected repository here, for a caller that must not get the access token
// itself: GitHub cannot narrow it to reading. ok is false with an app, whose tokens are narrowed instead.
func (s *Service) ReadRepositoryFile(ctx context.Context, userID, providerAccountID, repositoryID, branch, path string) (file RepositoryFile, ok bool, err error) {
	s, err = s.current(ctx)
	if err != nil {
		return RepositoryFile{}, false, err
	}
	if !s.cfg.GitHubTokens() {
		return RepositoryFile{}, false, nil
	}
	accountID, err := parseAccountID(providerAccountID)
	if err != nil {
		return RepositoryFile{}, true, errors.Join(ErrRepositoryAccessUnavailable, err)
	}
	repository, credential, err := s.connectedRepository(ctx, userID, accountID, repositoryID)
	if err != nil {
		return RepositoryFile{}, true, err
	}
	file, err = s.readFile(ctx, repository, credential.token, branch, path)
	return file, true, err
}

// ReadRepositoryFileWithToken reads one file with a token already issued for the repository, for a caller that must not get
// the token itself.
func (s *Service) ReadRepositoryFileWithToken(ctx context.Context, token, repositoryID, branch, path string) (RepositoryFile, error) {
	s, err := s.current(ctx)
	if err != nil {
		return RepositoryFile{}, err
	}
	repository, err := s.repositoryByID(ctx, token, repositoryID)
	if errors.Is(err, ErrRepoNotFound) {
		err = errors.Join(ErrRepositoryUnreachable, err)
	}
	if err != nil {
		return RepositoryFile{}, err
	}
	return s.readFile(ctx, repository, token, branch, path)
}

func (s *Service) readFile(ctx context.Context, repository Repo, token, branch, path string) (RepositoryFile, error) {
	reader, ok := s.client.(repositoryFileReader)
	if !ok {
		return RepositoryFile{}, ErrRepositoryAccessUnavailable
	}
	file, err := reader.ReadBranchFile(ctx, token, repository.Owner, repository.Name, branch, path)
	if accessTokenEnded(err) {
		err = errors.Join(ErrRepositoryUnreachable, err)
	}
	return file, err
}

func (c HTTPClient) ReadBranchFile(ctx context.Context, token, owner, name, branch, path string) (RepositoryFile, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return RepositoryFile{}, err
	}
	commit, _, err := client.Repositories.GetCommitSHA1(ctx, owner, name, "heads/"+branch, "")
	if err != nil {
		err = normalizeGitHubError(err)
		var refused APIError
		// 409: an empty repository. 422 and 404: no such branch.
		if errors.Is(err, ErrRepoNotFound) || errors.As(err, &refused) && (refused.StatusCode == http.StatusConflict || refused.StatusCode == http.StatusUnprocessableEntity) {
			return RepositoryFile{}, nil
		}
		return RepositoryFile{}, err
	}
	content, _, _, err := client.Repositories.GetContents(ctx, owner, name, path, &gh.RepositoryContentGetOptions{Ref: commit})
	if err != nil {
		if err = normalizeGitHubError(err); errors.Is(err, ErrRepoNotFound) {
			return RepositoryFile{Commit: commit}, nil
		}
		return RepositoryFile{}, err
	}
	if content == nil {
		return RepositoryFile{}, fmt.Errorf("%w: a directory is where the config file should be", ErrRepositoryAccessUnavailable)
	}
	text, err := content.GetContent() // refuses a file over GitHub's 1 MB for this call
	if err != nil {
		return RepositoryFile{}, errors.Join(ErrRepositoryAccessUnavailable, err)
	}
	return RepositoryFile{Commit: commit, Content: text}, nil
}
