package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"slices"
	"strconv"

	gh "github.com/google/go-github/v88/github"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

// repositoryCursor continues a listing: the accounts with repositories left, each with its next page.
type repositoryCursor struct {
	User     string
	Accounts []accountPage
	// PerAccount is each account's part of a page, fixed by the first one: GitHub counts pages in it.
	PerAccount, Limit int
	Private           bool
}
type accountPage struct {
	ID   int64
	Page int
}

// AccountFailure is a connected account whose repositories could not be listed.
type AccountFailure struct {
	AccountID string `json:"account_id"`
	Login     string `json:"login"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

// RepositoryPage is one page of the repositories of all of a person's accounts. An account that failed is named and
// does not hide the others'.
type RepositoryPage struct {
	Items      []Repo
	NextCursor string
	Failed     []AccountFailure
}

type repositoryPager interface {
	ListReposPage(context.Context, string, int, int, bool) ([]Repo, int, error)
}
type repositoryByID interface {
	GetRepoByID(context.Context, string, string) (Repo, error)
}

func (s *Service) RepositoryInventory(ctx context.Context, userID, cursor string, limit int, private bool) (RepositoryPage, error) {
	s, err := s.current(ctx)
	if err != nil {
		return RepositoryPage{}, err
	}
	pager, ok := s.client.(repositoryPager)
	if !ok {
		return RepositoryPage{}, ErrRepositoryAccessUnavailable
	}
	if userID == "" || limit < 1 || limit > paging.MaximumLimit {
		return RepositoryPage{}, ErrRepoNotFound
	}
	rows, err := s.db.Queries().ListGitHubAccounts(ctx, userID)
	if err != nil {
		return RepositoryPage{}, err
	}
	if len(rows) == 0 {
		return RepositoryPage{}, ErrNotConnected
	}
	position := repositoryCursor{User: userID, Limit: limit, Private: private, PerAccount: min(100, max(1, limit/len(rows)))} // GitHub answers at most 100 a page
	for _, row := range rows {
		position.Accounts = append(position.Accounts, accountPage{ID: row.AccountID, Page: 1})
	}
	if cursor != "" {
		value, err := s.openCursor(cursor)
		if err != nil || value.User != userID || value.Limit != limit || value.Private != private {
			return RepositoryPage{}, ErrRepoNotFound
		}
		position = value
	}
	page := RepositoryPage{Items: []Repo{}, Failed: []AccountFailure{}}
	// Accounts without repositories give nothing: go on until there is something to show, or no account left.
	for len(page.Items) == 0 && len(position.Accounts) > 0 {
		now := position.Accounts[:min(len(position.Accounts), limit/position.PerAccount)]
		later := position.Accounts[len(now):]
		position.Accounts = append(slices.Clone(later), s.listAccounts(ctx, pager, position, now, rows, &page)...)
	}
	if len(position.Accounts) > 0 {
		page.NextCursor, err = s.sealCursor(position)
	}
	return page, err
}

// listAccounts adds one page of each account to page and returns the accounts that have more.
func (s *Service) listAccounts(ctx context.Context, pager repositoryPager, position repositoryCursor, now []accountPage, rows []dbsqlc.ListGitHubAccountsRow, page *RepositoryPage) []accountPage {
	type listed struct {
		asked bool
		items []Repo
		next  int
		err   error
	}
	at := map[int64]int{}
	for _, account := range now {
		at[account.ID] = account.Page
	}
	left := []accountPage{}
	// Over the connected accounts: one disconnected since the first page is left out.
	for i, answer := range forEachAccount(rows, func(row dbsqlc.ListGitHubAccountsRow) (out listed) {
		var from int
		if from, out.asked = at[row.AccountID]; !out.asked {
			return out
		}
		credential, err := s.accountToken(ctx, position.User, row.AccountID)
		if err != nil {
			out.err = err
			return out
		}
		out.items, out.next, out.err = pager.ListReposPage(ctx, credential.token, from, position.PerAccount, position.Private)
		// An App token lists nothing until the App is installed: say so instead of "no repositories".
		if out.err == nil && from == 1 && len(out.items) == 0 {
			_, out.err = s.requireApp(ctx, position.User, row.AccountID, credential)
		}
		return out
	}) {
		switch {
		case !answer.asked:
		case answer.err != nil:
			page.Failed = append(page.Failed, s.accountFailure(ctx, rows[i], answer.err))
		default:
			page.Items = append(page.Items, answer.items...)
			if answer.next > 0 {
				left = append(left, accountPage{ID: rows[i].AccountID, Page: answer.next})
			}
		}
	}
	return left
}

func (s *Service) accountFailure(ctx context.Context, row dbsqlc.ListGitHubAccountsRow, err error) AccountFailure {
	failure := AccountFailure{AccountID: accountText(row.AccountID), Login: row.Login}
	switch {
	case errors.Is(err, ErrAppNotInstalled):
		failure.Code, failure.Message = "github_app_not_installed", "The Paperboat app is not installed on this GitHub account."
	case errors.Is(err, ErrMissingScopes), connectionBroken(err):
		failure.Code, failure.Message = "github_reconnect_required", "GitHub no longer accepts this connection. Connect the account again."
	default:
		supportreport.ObserveFromContext(ctx, "paperboat-server", "provider_github", "provider_call", "github_connection_unavailable", err)
		failure.Code, failure.Message = "provider_unavailable", "GitHub did not list this account's repositories. Try again."
	}
	return failure
}

// A cursor is sealed: it names accounts and is handed to clients.
func (s *Service) sealCursor(position repositoryCursor) (string, error) {
	raw, err := json.Marshal(position)
	if err != nil {
		return "", err
	}
	sealed, err := secrets.Encrypt(s.cfg.Secrets.EncryptionKey, string(raw))
	return base64.RawURLEncoding.EncodeToString(sealed), err
}

func (s *Service) openCursor(cursor string) (repositoryCursor, error) {
	var value repositoryCursor
	if len(cursor) > 4096 {
		return value, ErrRepoNotFound
	}
	sealed, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return value, err
	}
	raw, err := secrets.Decrypt(s.cfg.Secrets.EncryptionKey, sealed)
	if err != nil {
		return value, err
	}
	err = json.Unmarshal([]byte(raw), &value)
	if err == nil && (value.PerAccount < 1 || value.PerAccount > value.Limit) {
		err = ErrRepoNotFound
	}
	return value, err
}

func (c HTTPClient) ListReposPage(ctx context.Context, token string, page, limit int, private bool) ([]Repo, int, error) {
	client, err := c.sdkClient(token)
	if err != nil {
		return nil, 0, err
	}
	visibility := "all"
	if private {
		visibility = "private"
	}
	items, response, err := client.Repositories.ListByAuthenticatedUser(ctx, &gh.RepositoryListByAuthenticatedUserOptions{Affiliation: "owner,collaborator,organization_member", Visibility: visibility, Sort: "full_name", Direction: "asc", ListOptions: gh.ListOptions{Page: page, PerPage: limit}})
	if err != nil {
		return nil, 0, normalizeGitHubError(err)
	}
	out := make([]Repo, 0, len(items))
	for _, item := range items {
		out = append(out, repoFromSDK(item))
	}
	next := 0
	if response != nil {
		next = response.NextPage
	}
	return out, next, nil
}
func (c HTTPClient) GetRepoByID(ctx context.Context, token, id string) (Repo, error) {
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || number < 1 {
		return Repo{}, ErrRepoNotFound
	}
	client, err := c.sdkClient(token)
	if err != nil {
		return Repo{}, err
	}
	item, _, err := client.Repositories.GetByID(ctx, number)
	if err != nil {
		return Repo{}, normalizeGitHubError(err)
	}
	return repoFromSDK(item), nil
}
func (s *Service) repositoryByID(ctx context.Context, token, id string) (Repo, error) {
	if client, ok := s.client.(repositoryByID); ok {
		return client.GetRepoByID(ctx, token, id)
	}
	// Test/provider adapters without immutable-ID lookup still resolve against current access.
	items, err := s.client.ListRepos(ctx, token)
	if err != nil {
		return Repo{}, err
	}
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return Repo{}, ErrRepoNotFound
}
func (f *FakeClient) ListReposPage(ctx context.Context, token string, page, limit int, private bool) ([]Repo, int, error) {
	items, err := f.ListRepos(ctx, token)
	if err != nil {
		return nil, 0, err
	}
	filtered := []Repo{}
	for _, item := range items {
		if !private || item.Private {
			filtered = append(filtered, item)
		}
	}
	start := (page - 1) * limit
	if start >= len(filtered) {
		return []Repo{}, 0, nil
	}
	end := start + limit
	next := 0
	if end < len(filtered) {
		next = page + 1
	} else {
		end = len(filtered)
	}
	return filtered[start:end], next, nil
}
