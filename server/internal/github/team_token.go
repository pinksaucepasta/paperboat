package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	gh "github.com/google/go-github/v88/github"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

// On a server without a GitHub app a team connects a repository with a fine-grained access token made for only that
// repository, to read it. Members' machines get this token itself, so it is checked before it is stored: GitHub names no
// permissions of a token. It belongs to the team's connection and to nobody's GitHub account here.

var (
	ErrTokenManyRepositories = errors.New("the github access token reaches more than one private repository")
	ErrTokenOtherRepository  = errors.New("the github access token is for another repository")
	ErrTokenWrites           = errors.New("the github access token may change the repository")
)

// TeamTokenRepository is the one repository a team's access token reads, and the token, encrypted.
type TeamTokenRepository struct {
	Repo
	Sealed []byte
	// ExpiresAt is zero for a token without an end.
	ExpiresAt time.Time
}

type tokenWriteProber interface {
	TokenMayWrite(ctx context.Context, token, owner, name string) (bool, error)
}

// TeamTokenRepository checks an access token for a team: it reaches exactly one private repository (repositoryID, unless
// empty) and cannot change it. No error holds the token.
func (s *Service) TeamTokenRepository(ctx context.Context, repositoryID, token string) (TeamTokenRepository, error) {
	s, err := s.current(ctx)
	if err != nil {
		return TeamTokenRepository{}, err
	}
	prober, ok := s.client.(tokenWriteProber)
	if !ok || !s.cfg.GitHubTokens() {
		return TeamTokenRepository{}, ErrClientNotConfigured
	}
	token, err = cleanAccessToken(token)
	if err != nil {
		return TeamTokenRepository{}, err
	}
	repository, err := s.onlyRepository(ctx, token)
	if err != nil {
		return TeamTokenRepository{}, err
	}
	maker, err := s.client.CurrentUser(ctx, token) // for the end of the token, which GitHub says there
	if err != nil {
		return TeamTokenRepository{}, tokenRefusal(err)
	}
	if s.endsNow(maker) {
		return TeamTokenRepository{}, ErrTokenRefused
	}
	if repositoryID != "" && repository.ID != repositoryID {
		return TeamTokenRepository{}, ErrTokenOtherRepository
	}
	writes, err := prober.TokenMayWrite(ctx, token, repository.Owner, repository.Name)
	if err != nil {
		return TeamTokenRepository{}, tokenRefusal(err)
	}
	if writes {
		return TeamTokenRepository{}, ErrTokenWrites
	}
	sealed, err := secrets.Encrypt(s.cfg.Secrets.EncryptionKey, token)
	return TeamTokenRepository{Repo: repository, Sealed: sealed, ExpiresAt: maker.TokenExpiresAt}, err
}

// onlyRepository is the one private repository the token reaches.
func (s *Service) onlyRepository(ctx context.Context, token string) (Repo, error) {
	pager, ok := s.client.(repositoryPager)
	if !ok {
		return Repo{}, ErrClientNotConfigured
	}
	repositories, _, err := pager.ListReposPage(ctx, token, 1, 2, true)
	if err != nil {
		return Repo{}, tokenRefusal(err)
	}
	if len(repositories) > 1 {
		return Repo{}, ErrTokenManyRepositories
	}
	if len(repositories) == 0 || !repositories[0].Private || repositories[0].CloneURL == "" || repositories[0].DefaultBranch == "" {
		return Repo{}, ErrTokenNoRepositories
	}
	return repositories[0], nil
}

// openTeamToken decrypts a team's access token and asks GitHub again that it reaches this repository and no other: what a
// token reaches can be changed on GitHub at any time.
func (s *Service) openTeamToken(ctx context.Context, sealed []byte, repositoryID string) (Repo, string, error) {
	s, err := s.current(ctx)
	if err != nil {
		return Repo{}, "", err
	}
	if !s.cfg.GitHubTokens() { // connected before the server got its app
		return Repo{}, "", ErrRepositoryUnreachable
	}
	token, err := secrets.Decrypt(s.cfg.Secrets.EncryptionKey, sealed)
	if err != nil {
		return Repo{}, "", errors.Join(ErrRepositoryAccessUnavailable, err)
	}
	repository, err := s.onlyRepository(ctx, token)
	if err == nil && repository.ID != repositoryID {
		err = ErrTokenOtherRepository
	}
	for _, final := range []error{ErrTokenRefused, ErrTokenNoRepositories, ErrTokenManyRepositories, ErrTokenOtherRepository} {
		if errors.Is(err, final) {
			err = errors.Join(ErrRepositoryUnreachable, err)
			break
		}
	}
	return repository, token, err
}

// IssueTeamTokenAccess gives a machine the team's access token for the repository.
func (s *Service) IssueTeamTokenAccess(ctx context.Context, sealed []byte, repositoryID string) (RepositoryAccess, error) {
	_, token, err := s.openTeamToken(ctx, sealed, repositoryID)
	if err != nil {
		return RepositoryAccess{}, err
	}
	return RepositoryAccess{Token: token, ExpiresAt: s.now().UTC().Add(15 * time.Minute)}, nil
}

// ReadTeamTokenFile reads one file here, for a caller that must not get the access token itself.
func (s *Service) ReadTeamTokenFile(ctx context.Context, sealed []byte, repositoryID, branch, path string) (RepositoryFile, error) {
	repository, token, err := s.openTeamToken(ctx, sealed, repositoryID)
	if err != nil {
		return RepositoryFile{}, err
	}
	return s.readFile(ctx, repository, token, branch, path)
}

// TokenMayWrite asks GitHub for two changes that cannot succeed: a branch at a commit that does not exist (Contents) and
// an empty deploy key (Administration). A token without the permission is refused before GitHub looks at the request
// (403, "not accessible by personal access token"); any answer about the request itself means it has the permission.
// Every other answer proves nothing and is an error.
func (c HTTPClient) TokenMayWrite(ctx context.Context, token, owner, name string) (bool, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return false, err
	}
	for _, change := range []func() error{
		func() error {
			_, _, err := client.Git.CreateRef(ctx, owner, name, gh.CreateRef{Ref: "refs/heads/paperboat-token-check", SHA: strings.Repeat("1", 40)})
			return err
		},
		func() error {
			_, _, err := client.Repositories.CreateKey(ctx, owner, name, &gh.Key{})
			if errors.Is(normalizeGitHubError(err), ErrRepoNotFound) { // GitHub's answer to who does not administer it
				return APIError{StatusCode: http.StatusForbidden, Message: noTokenPermission}
			}
			return err
		},
	} {
		err := normalizeGitHubError(change())
		var answer APIError
		if err == nil || errors.As(err, &answer) && (answer.StatusCode == http.StatusConflict || answer.StatusCode == http.StatusUnprocessableEntity) {
			return true, nil
		}
		if answer.StatusCode != http.StatusForbidden || !strings.Contains(answer.Message, noTokenPermission) {
			return false, fmt.Errorf("github did not say whether the access token may write: %w", err)
		}
	}
	return false, nil
}
