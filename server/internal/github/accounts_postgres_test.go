package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// gitHubSide is GitHub with several accounts: a token "<name>-…" acts as the account of that name.
type gitHubSide struct {
	FakeClient
	accounts map[string]*gitHubSideAccount
	// refreshing, when set, holds every renewal until all of them have started.
	refreshing *sync.WaitGroup
}

type gitHubSideAccount struct {
	user    GitHubUser
	repos   []Repo
	revoked bool
}

func (g *gitHubSide) as(token string) (*gitHubSideAccount, error) {
	name, _, _ := strings.Cut(token, "-")
	account := g.accounts[name]
	if account == nil || account.revoked {
		return nil, APIError{StatusCode: http.StatusUnauthorized, Message: "Bad credentials"}
	}
	return account, nil
}

func (g *gitHubSide) ExchangeOAuthCode(_ context.Context, in OAuthExchangeInput) (OAuthToken, error) {
	return OAuthToken{AccessToken: in.Code + "-access", RefreshToken: in.Code + "-refresh", ExpiresAt: time.Now().Add(8 * time.Hour)}, nil
}

func (g *gitHubSide) RefreshOAuthToken(ctx context.Context, in OAuthRefreshInput) (OAuthToken, error) {
	g.refreshing.Done()
	started := make(chan struct{})
	go func() { g.refreshing.Wait(); close(started) }()
	select {
	case <-started:
	case <-ctx.Done():
		return OAuthToken{}, ctx.Err()
	}
	name, _, _ := strings.Cut(in.RefreshToken, "-")
	return OAuthToken{AccessToken: name + "-renewed", RefreshToken: name + "-refresh2", ExpiresAt: time.Now().Add(8 * time.Hour)}, nil
}

func (g *gitHubSide) CurrentUser(_ context.Context, token string) (GitHubUser, error) {
	account, err := g.as(token)
	if err != nil {
		return GitHubUser{}, err
	}
	return account.user, nil
}

func (g *gitHubSide) AppInstalled(_ context.Context, token string, accountID int64) (bool, string, error) {
	account, err := g.as(token)
	if err != nil {
		return false, "", err
	}
	return account.user.ID == accountID, account.user.Login, nil
}

func (g *gitHubSide) ListReposPage(_ context.Context, token string, page, limit int, _ bool) ([]Repo, int, error) {
	account, err := g.as(token)
	if err != nil {
		return nil, 0, err
	}
	return (&FakeClient{Repos: byName(account.repos)}).ListReposPage(context.Background(), token, page, limit, true)
}

func byName(repos []Repo) map[string]Repo {
	out := map[string]Repo{}
	for _, repo := range repos {
		out[repo.Owner+"/"+repo.Name] = repo
	}
	return out
}

func (g *gitHubSide) GetRepoByID(_ context.Context, token, id string) (Repo, error) {
	account, err := g.as(token)
	if err != nil {
		return Repo{}, err
	}
	if i := slices.IndexFunc(account.repos, func(repo Repo) bool { return repo.ID == id }); i >= 0 {
		return account.repos[i], nil
	}
	return Repo{}, ErrRepoNotFound
}

func TestSeveralGitHubAccounts(t *testing.T) {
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
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	number := time.Now().UnixNano()
	suffix := fmt.Sprint(number)
	user, other := "usr_accounts_"+suffix, "usr_accounts_other_"+suffix
	for _, id := range []string{user, other} {
		exec(`INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$1,$2,'active')`, id, id+"@example.test")
	}
	repo := func(owner, name, id string) Repo {
		return Repo{ID: id, Owner: owner, Name: name, DefaultBranch: "main", CloneURL: "https://github.example.test/" + owner + "/" + name + ".git", Private: true}
	}
	home, work := fmt.Sprint(number), fmt.Sprint(number+1)
	client := &gitHubSide{accounts: map[string]*gitHubSideAccount{
		"home": {user: GitHubUser{ID: number, Login: "ana"}, repos: []Repo{repo("ana", "dotfiles", "101"), repo("shared", "both", "300")}},
		"work": {user: GitHubUser{ID: number + 1, Login: "ana-work"}, repos: []Repo{repo("ana-work", "config", "201"), repo("shared", "both", "300")}},
	}}
	client.FakeClient.User.Login = "ana" // whose config repository CreateRepo makes
	cfg := config.Config{}
	cfg.Secrets.EncryptionKey = "accounts-test-encryption-key"
	cfg.GitHub.AppID, cfg.GitHub.ConfigRepoName, cfg.GitHub.ConfigRepoBranch = "1", "paperboat-config", "main"
	service := NewService(store, audit.NewWriter(store), client, cfg)
	scoper := &fixedScoper{token: "scoped"}
	service.scoper = scoper
	connect := func(code string) Connection {
		t.Helper()
		connection, err := service.CompleteOAuth(ctx, user, code, "")
		if err != nil {
			t.Fatal(err)
		}
		return connection
	}
	accounts := func(status Status) string {
		out := []string{}
		for _, account := range status.Accounts {
			out = append(out, fmt.Sprintf("%s broken=%t", account.Login, account.ReconnectRequired))
		}
		return strings.Join(out, ", ")
	}

	// The first account gets the private config repository, the second does not.
	if first := connect("home"); first.ConnectedAccountID != home || client.Created != 1 || !first.ConfigRepoProvisioned {
		t.Fatalf("first = %+v, made %d repositories", first, client.Created)
	}
	if second := connect("work"); second.ConnectedAccountID != work || client.Created != 1 || accounts(second.Status) != "ana broken=false, ana-work broken=false" {
		t.Fatalf("second = %+v, made %d repositories", second, client.Created)
	}
	// Somebody else cannot take a connected account.
	if _, err := service.CompleteOAuth(ctx, other, "work", ""); !errors.Is(err, ErrIdentityLinkedToAnotherUser) {
		t.Fatalf("connected by somebody else: %v", err)
	}
	// Renamed on GitHub: the same account, with its new login, also when it is connected again.
	client.accounts["home"].user.Login = "ana-renamed"
	if status, err := service.Status(ctx, user); err != nil || accounts(status) != "ana-renamed broken=false, ana-work broken=false" {
		t.Fatalf("renamed = %s %v", accounts(status), err)
	}
	if again := connect("home"); again.ConnectedAccountID != home || accounts(again.Status) != "ana-renamed broken=false, ana-work broken=false" {
		t.Fatalf("connected again = %s", accounts(again.Status))
	}

	// A machine on a repository of each account: its access comes from that account.
	for _, machine := range []struct{ name, account, external, display string }{{"home", home, "101", "ana/dotfiles"}, {"work", work, "201", "ana-work/config"}} {
		if _, account, err := service.ResolvePrivateRepository(ctx, user, machine.external); err != nil || account != machine.account {
			t.Fatalf("%s resolves to account %q, %v", machine.display, account, err)
		}
		id := "_" + machine.name + suffix
		exec(`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$1,$2)`, "env"+id, user)
		exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,seat_state) VALUES ($1,$2,$3,$4,'linux','arm64','/workspace','occupied')`, "mch"+id, user, "env"+id, machine.name)
		exec(`INSERT INTO paperboat.control_config_repositories (id,owner_user_id,provider,external_ref,external_repository_id,display_name,provider_account_id) VALUES ($1,$2,'github',$3,$3,$4,$5)`, "repo"+id, user, machine.external, machine.display, machine.account)
		exec(`INSERT INTO paperboat.control_config_assignments (id,environment_id,repository_id,machine_id) VALUES ($1,$2,$3,$4)`, "asn"+id, "env"+id, "repo"+id, "mch"+id)
		if _, err := service.IssueUserRepositoryAccess(ctx, user, machine.account, machine.external, "read"); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"home-access/ana/101/read", "work-access/ana-work/201/read"}; !slices.Equal(scoper.calls, want) {
		t.Fatalf("tokens used = %v, want %v", scoper.calls, want)
	}
	// The other account's token is never used for a repository, although the person has both.
	if _, err := service.IssueUserRepositoryAccess(ctx, user, home, "201", "read"); !errors.Is(err, ErrRepositoryUnreachable) {
		t.Fatalf("a repository through the wrong account: %v", err)
	}

	// Pages hold every account's repositories; a cursor is the person's own.
	listed := map[string]int{}
	cursor := ""
	for range 2 {
		page, err := service.RepositoryInventory(ctx, user, cursor, 2, true)
		if err != nil || len(page.Items) != 2 || len(page.Failed) != 0 {
			t.Fatalf("page = %+v, %v", page, err)
		}
		for _, item := range page.Items {
			listed[item.ID]++
		}
		if page.NextCursor != "" {
			if _, err := service.RepositoryInventory(ctx, other, page.NextCursor, 2, true); err == nil {
				t.Fatal("somebody else read on with the cursor")
			}
		}
		cursor = page.NextCursor
	}
	if cursor != "" || listed["101"] != 1 || listed["201"] != 1 || listed["300"] != 2 {
		t.Fatalf("listed = %v, cursor left %t", listed, cursor != "")
	}

	// Both renew at the same moment: neither waits for the other's.
	exec(`UPDATE paperboat.github_accounts SET expires_at=now()-interval '1 minute' WHERE user_id=$1`, user)
	client.refreshing = &sync.WaitGroup{}
	client.refreshing.Add(2)
	var renewals sync.WaitGroup
	for id, want := range map[int64]string{number: "home-renewed", number + 1: "work-renewed"} {
		renewals.Go(func() {
			if credential, err := service.accountToken(ctx, user, id); err != nil || credential.token != want {
				t.Errorf("renewed = %q, %v; want %s", credential.token, err, want)
			}
		})
	}
	renewals.Wait()

	// Revoked at GitHub: that account says so, everything of the other goes on.
	client.accounts["work"].revoked = true
	if status, err := service.Status(ctx, user); err != nil || accounts(status) != "ana-renamed broken=false, ana-work broken=true" {
		t.Fatalf("revoked = %s %v", accounts(status), err)
	}
	page, err := service.RepositoryInventory(ctx, user, "", 50, true)
	if err != nil || len(page.Items) != 2 || len(page.Failed) != 1 || page.Failed[0].AccountID != work || page.Failed[0].Code != "github_reconnect_required" {
		t.Fatalf("repositories with one account revoked = %+v, %v", page, err)
	}
	if _, err := service.IssueUserRepositoryAccess(ctx, user, home, "101", "read"); err != nil {
		t.Fatalf("the healthy account's machine: %v", err)
	}
	if _, err := service.IssueUserRepositoryAccess(ctx, user, work, "201", "read"); err == nil {
		t.Fatal("a revoked account gave access")
	}

	// Disconnecting is refused while a machine uses the account's repository, and then takes only that account.
	var inUse ConnectionInUseError
	if _, err := service.Disconnect(ctx, user, work); !errors.As(err, &inUse) || inUse.Repository != "ana-work/config" {
		t.Fatalf("disconnect in use: %v", err)
	}
	if _, err := service.Disconnect(ctx, other, work); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("disconnected by somebody else: %v", err)
	}
	exec(`UPDATE paperboat.control_config_assignments SET revoked_at=now() WHERE id=$1`, "asn_work"+suffix)
	if status, err := service.Disconnect(ctx, user, work); err != nil || accounts(status) != "ana-renamed broken=false" {
		t.Fatalf("disconnected = %s %v", accounts(status), err)
	}
	for id, want := range map[string]string{"repo_home" + suffix: "active", "repo_work" + suffix: "disconnected"} {
		var state string
		if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.control_config_repositories WHERE id=$1`, id).Scan(&state); err != nil || state != want {
			t.Errorf("%s is %q, %v; want %s", id, state, err, want)
		}
	}
}
