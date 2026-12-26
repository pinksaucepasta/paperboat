package github

import (
	"bytes"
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
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

func panelTestStore(t *testing.T) *db.DB {
	t.Helper()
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
	// The admin the audit log names.
	if _, err := store.SQL().ExecContext(context.Background(), `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('operator_test','operator_test','operator_test@example.test','active') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	return store
}

// An admin of a self-hosted server makes its GitHub App in the panel: only the session that began can finish, once, and
// every server process then uses the app until it is removed. Its secrets are encrypted and in no answer or error.
func TestTheGitHubAppMadeInThePanel(t *testing.T) {
	store := panelTestStore(t)
	ctx := context.Background()
	clear := func() {
		for _, table := range []string{"github_app", "github_app_setups"} {
			if _, err := store.SQL().ExecContext(ctx, `DELETE FROM paperboat.`+table); err != nil {
				t.Fatal(err)
			}
		}
	}
	clear()
	t.Cleanup(clear)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	private := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	good, _ := json.Marshal(map[string]any{"id": 77, "slug": "paperboat-acme", "name": "Paperboat Acme", "client_id": "Iv1.panel", "client_secret": "s3cret-client", "pem": private, "webhook_secret": nil})
	status, answer, asked := http.StatusCreated, string(good), 0
	gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.Method+" "+r.URL.Path != "POST /app-manifests/code-1/conversions" {
			t.Errorf("asked for %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		fmt.Fprint(w, answer)
	}))
	t.Cleanup(gitHub.Close)
	cfg := tokenConfig()
	cfg.HTTP.AdminOrigin, cfg.HTTP.BrowserLoginOrigin, cfg.HTTP.PublicBaseURL = "https://admin.example.test", "https://app.example.test", "https://api.example.test"
	cfg.Providers.GitHub.BaseURL = gitHub.URL
	process := func(cfg config.Config) *Service {
		s := NewService(store, audit.NewWriter(store), &FakeClient{}, cfg)
		s.UseStoredApp(gitHub.Client())
		return s
	}
	service, other := process(cfg), process(cfg)
	start := func(session, organization string, everyone bool) (state string, manifest map[string]any, page *url.URL) {
		t.Helper()
		setup, err := service.StartApp(ctx, session, organization, everyone)
		if err != nil {
			t.Fatal(err)
		}
		if page, err = url.Parse(setup.URL); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(setup.Manifest), &manifest); err != nil {
			t.Fatal(err)
		}
		return page.Query().Get("state"), manifest, page
	}
	state, manifest, page := start("session-a", "", false)
	if page.Scheme+"://"+page.Host+page.Path != "https://github.example.test/settings/apps/new" || len(state) < 32 {
		t.Fatalf("GitHub's page = %s", page)
	}
	got, _ := json.Marshal(manifest)
	const want = `{"callback_urls":["https://api.example.test/v1/github/oauth/callback"],"default_permissions":{"administration":"write","contents":"write","metadata":"read"},"hook_attributes":{"active":false,"url":"https://api.example.test"},"name":"Paperboat app.example.test","public":false,"redirect_url":"https://admin.example.test/settings/github","request_oauth_on_install":true,"url":"https://app.example.test"}`
	if string(got) != want {
		t.Fatalf("manifest = %s", got)
	}
	if _, manifest, page := start("session-a", "acme-inc", true); page.Path != "/organizations/acme-inc/settings/apps/new" || manifest["public"] != true {
		t.Fatalf("for an organization: %s %v", page, manifest["public"])
	}
	for _, name := range []string{"a/b", "../x", "-a", "a--b", strings.Repeat("a", 40)} {
		if _, err := service.StartApp(ctx, "session-a", name, false); !errors.Is(err, ErrAppInput) {
			t.Fatalf("organization %q: %v", name, err)
		}
	}
	finish := func(session, state, code string, want error) {
		t.Helper()
		err := service.FinishApp(ctx, "operator_test", session, state, code)
		if !errors.Is(err, want) || want == nil && err != nil {
			t.Fatalf("finished with %v, want %v", err, want)
		}
		if err != nil && (strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "code-1") || strings.Contains(err.Error(), "PRIVATE")) {
			t.Fatalf("a secret is in the error: %v", err)
		}
	}
	finish("session-b", state, "code-1", ErrAppExpired)
	finish("session-a", "unknown", "code-1", ErrAppExpired)
	finish("session-a", state, "../user", ErrAppInput)
	if asked != 0 {
		t.Fatal("GitHub was asked before the state was checked")
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.github_app_setups SET expires_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	finish("session-a", state, "code-1", ErrAppExpired)
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"an old code":    {404, `{"message":"s3cret"}`, ErrAppRefused},
		"no key":         {201, `{"id":77,"slug":"a","name":"a","client_id":"a","client_secret":"s3cret"}`, ErrAppRefused},
		"a bad key":      {201, `{"id":77,"slug":"a","name":"a","client_id":"a","client_secret":"s3cret","pem":"s3cret"}`, ErrAppRefused},
		"a strange slug": {201, strings.Replace(string(good), "paperboat-acme", "../x", 1), ErrAppRefused},
		"too much":       {201, `{"x":"` + strings.Repeat("x", 1<<20) + `"}`, ErrAppRefused},
		"an outage":      {502, `s3cret`, ErrRepositoryAccessUnavailable},
	} {
		t.Log(name)
		status, answer = tc.status, tc.body
		state, _, _ := start("session-a", "", false)
		finish("session-a", state, "code-1", tc.want)
		finish("session-a", state, "code-1", ErrAppExpired) // used up
	}
	status, answer = http.StatusCreated, string(good)
	section := func(s *Service, want PanelApp) {
		t.Helper()
		got, err := s.PanelApp(ctx)
		if got.People, got.Teams = 0, 0; err != nil || got != want {
			t.Fatalf("section = %+v %v", got, err)
		}
	}
	section(service, PanelApp{Source: "none"})
	state, _, _ = start("session-a", "", false)
	late, _, _ := start("session-a", "", false)
	finish("session-a", state, "code-1", nil)
	finish("session-a", late, "code-1", ErrAppSecond)
	if _, err := service.StartApp(ctx, "session-a", "", false); !errors.Is(err, ErrAppExists) {
		t.Fatalf("a second app: %v", err)
	}
	section(other, PanelApp{Source: "panel", Name: "Paperboat Acme", URL: "https://github.example.test/apps/paperboat-acme"})
	var secret, sealedKey []byte
	if err := store.SQL().QueryRowContext(ctx, `SELECT client_secret_ciphertext,private_key_ciphertext FROM paperboat.github_app`).Scan(&secret, &sealedKey); err != nil || bytes.Contains(secret, []byte("s3cret")) || bytes.Contains(sealedKey, []byte("PRIVATE")) {
		t.Fatalf("stored in the clear: %v", err)
	}
	// The other process uses the app at once.
	now, err := other.current(ctx)
	if err != nil || now.cfg.GitHubTokens() || now.cfg.GitHub.AppID != "77" || now.cfg.Secrets.GitHubClientSecret != "s3cret-client" || now.app == nil || now.tokenURL() != "" {
		t.Fatalf("the other process: %v", err)
	}
	if address, err := now.OAuthAuthorizeURL("state", ""); err != nil || !strings.Contains(address, "client_id=Iv1.panel") {
		t.Fatalf("GitHub sign-in = %q %v", address, err)
	}
	if _, err := other.ConnectToken(ctx, "nobody", accessTokenPrefix+strings.Repeat("x", 60), NativeLinkProof{}); !errors.Is(err, ErrClientNotConfigured) {
		t.Fatalf("a token beside the app: %v", err)
	}
	// An app in the settings file wins, and the panel changes nothing then.
	fromFile := cfg
	fromFile.GitHub.AppID, fromFile.Secrets.GitHubClientID = "1", "Iv1.file"
	file := process(fromFile)
	section(file, PanelApp{Source: "file"})
	if now, err := file.current(ctx); err != nil || now.cfg.GitHub.AppID != "1" {
		t.Fatalf("beside the settings file: %v", err)
	}
	if err := file.RemoveApp(ctx, "operator_test"); !errors.Is(err, ErrAppFromFile) {
		t.Fatalf("removed from the settings file: %v", err)
	}
	// A server that never called UseStoredApp (the hosted one) does not read it.
	if has, err := NewService(store, nil, &FakeClient{}, cfg).HasStoredApp(ctx); has || err != nil {
		t.Fatalf("read without own accounts: %v", err)
	}
	if err := service.RemoveApp(ctx, "operator_test"); err != nil {
		t.Fatal(err)
	}
	if err := service.RemoveApp(ctx, "operator_test"); !errors.Is(err, ErrAppNone) {
		t.Fatalf("removed twice: %v", err)
	}
	if now, err := other.current(ctx); err != nil || !now.cfg.GitHubTokens() || now.tokenURL() == "" {
		t.Fatalf("after removing: %v", err)
	}
	var events, leaked int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE a::text LIKE '%s3cret%') FROM paperboat.audit_events a WHERE resource_id='paperboat-acme' AND event_type IN ('github_app.connected','github_app.removed')`).Scan(&events, &leaked); err != nil || events < 2 || leaked != 0 {
		t.Fatalf("audit events = %d, with a secret %d, %v", events, leaked, err)
	}
}

// The server gets its GitHub App, and loses it again: whoever connected before is told, sees why nothing syncs, and connects
// the same account the new way. The stored credential is replaced, and repositories and assignments stay as they were.
func TestConnectionsFollowTheServersWayToGitHub(t *testing.T) {
	store := panelTestStore(t)
	ctx := context.Background()
	number := time.Now().UnixNano()
	person, owner, admin, member := fmt.Sprintf("usr_way_%d", number), fmt.Sprintf("usr_way_owner_%d", number), fmt.Sprintf("usr_way_admin_%d", number), fmt.Sprintf("usr_way_member_%d", number)
	team := fmt.Sprintf("way-%d", number)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`DELETE FROM paperboat.github_app`)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.github_app`) })
	for _, id := range []string{person, owner, admin, member} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$2,true,'active')`, id, id+"@example.test")
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'admin',true),($1,$4,1,'member',true)`, team, owner, admin, member)
	exec(`INSERT INTO paperboat.team_config_repositories(team_id,external_repository_id,token_ciphertext,display_name,clone_url,default_branch,connected_by)
 VALUES($1,'4242','x','acme/config','https://git.example.test/acme/config.git','main',$2)`, team, admin)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app, _ := json.Marshal(map[string]any{"id": number, "slug": "paperboat-way", "name": "Way", "client_id": "Iv1.way", "client_secret": "secret",
		"pem": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(app)
	}))
	t.Cleanup(gitHub.Close)
	cfg := tokenConfig()
	cfg.HTTP.AdminOrigin, cfg.HTTP.BrowserLoginOrigin, cfg.HTTP.PublicBaseURL = "https://admin.example.test", "https://app.example.test", "https://api.example.test"
	cfg.Providers.GitHub.BaseURL = gitHub.URL
	cfg.Mail.SMTPHost, cfg.Mail.ConsoleOrigin = "smtp.example.test", "https://app.example.test"
	client := &FakeClient{User: GitHubUser{ID: number, Login: "ana"}, Repos: map[string]Repo{
		"ana/dotfiles": {ID: "101", Owner: "ana", Name: "dotfiles", Private: true, DefaultBranch: "main", CloneURL: "https://git.example.test/ana/dotfiles.git"}}}
	service := NewService(store, audit.NewWriter(store), client, cfg)
	service.scoper = &fixedScoper{token: "scoped"}
	service.UseStoredApp(gitHub.Client())

	accessToken := accessTokenPrefix + strings.Repeat("x", 60)
	if _, err := service.ConnectToken(ctx, person, accessToken, NativeLinkProof{}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, "env_"+person, person)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,seat_state) VALUES($1,$2,$3,'way','linux','arm64','/workspace','occupied')`, "mch_"+person, person, "env_"+person)
	exec(`INSERT INTO paperboat.control_config_repositories(id,owner_user_id,provider,external_ref,external_repository_id,display_name,provider_account_id) VALUES($1,$2,'github','101','101','ana/dotfiles',$3)`, "repo_"+person, person, accountText(number))
	exec(`INSERT INTO paperboat.control_config_assignments(id,environment_id,repository_id,machine_id) VALUES($1,$2,$3,$4)`, "asn_"+person, "env_"+person, "repo_"+person, "mch_"+person)
	rows := func() (text string) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT string_agg(r::text,'|' ORDER BY id) FROM paperboat.control_config_repositories r WHERE owner_user_id=$1)||(SELECT string_agg(a::text,'|') FROM paperboat.control_config_assignments a WHERE machine_id=$2)`, person, "mch_"+person).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	before := rows()
	stored := func() (string, bool) {
		t.Helper()
		var sealed, refresh []byte
		if err := store.SQL().QueryRowContext(ctx, `SELECT token_ciphertext,refresh_token_ciphertext FROM paperboat.github_accounts WHERE user_id=$1`, person).Scan(&sealed, &refresh); err != nil {
			t.Fatal(err)
		}
		token, err := secrets.Decrypt(cfg.Secrets.EncryptionKey, sealed)
		if err != nil {
			t.Fatal(err)
		}
		return token, len(refresh) > 0
	}
	changed := func(when string, want bool) {
		t.Helper()
		status, err := service.Status(ctx, person)
		if err != nil || len(status.Accounts) != 1 || status.Accounts[0].SignInChanged != want || status.Accounts[0].ReconnectRequired != want {
			t.Fatalf("%s: %+v %v", when, status.Accounts, err)
		}
		if _, err := service.IssueUserRepositoryAccess(ctx, person, accountText(number), "101", "read"); want && !errors.Is(err, ErrRepositoryUnreachable) || !want && err != nil {
			t.Fatalf("%s: a machine got %v", when, err)
		}
	}
	told := func(when string, want map[string]int) {
		t.Helper()
		for user, want := range want {
			var bell, mail int
			if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.announcements WHERE audience_value=$1),(SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload::text LIKE '%'||$1||'@example.test%')`, user).Scan(&bell, &mail); err != nil || bell != want || mail != want {
				t.Fatalf("%s: %s heard %d times in the bell and %d by mail, want %d: %v", when, user, bell, mail, want, err)
			}
		}
	}
	addApp := func() {
		t.Helper()
		setup, err := service.StartApp(ctx, "session", "", false)
		if err != nil {
			t.Fatal(err)
		}
		page, err := url.Parse(setup.URL)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.FinishApp(ctx, "operator_test", "session", page.Query().Get("state"), "code"); err != nil {
			t.Fatal(err)
		}
	}
	changed("connected with a token", false)

	addApp()
	changed("the app was added", true)
	told("the app was added", map[string]int{person: 1, owner: 1, admin: 1, member: 0})
	client.Token = OAuthToken{AccessToken: "ghu_app", RefreshToken: "ghr_app", ExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(24 * time.Hour)}
	if _, err := service.CompleteOAuth(ctx, person, "code", ""); err != nil {
		t.Fatal(err)
	}
	changed("connected through the app", false)
	if token, refresh := stored(); token != "ghu_app" || !refresh {
		t.Fatalf("the access token was kept: refresh=%t", refresh)
	}
	if client.Created != 0 || rows() != before {
		t.Fatalf("repositories made=%d, rows %s, before %s", client.Created, rows(), before)
	}

	// The app is removed after its token ran out: nothing asks GitHub to renew it. The team never connected the new way, so
	// its token works again and nobody hears of it.
	exec(`UPDATE paperboat.github_accounts SET expires_at=now()-interval '1 minute' WHERE user_id=$1`, person)
	if err := service.RemoveApp(ctx, "operator_test"); err != nil {
		t.Fatal(err)
	}
	changed("the app was removed", true)
	told("the app was removed", map[string]int{person: 2, owner: 1, admin: 1, member: 0})
	if token, refresh := stored(); token != removedAppToken || refresh {
		t.Fatalf("the removed app's sign-in was kept: refresh=%t", refresh)
	}

	// Another app before anybody connected again: what came through the first one is no good, and everyone hears of it.
	exec(`UPDATE paperboat.team_config_repositories SET installation_id=77,token_ciphertext=NULL,app_removed=true WHERE team_id=$1`, team)
	app = bytes.Replace(app, []byte(fmt.Sprint(number)), []byte(fmt.Sprint(number+1)), 1)
	addApp()
	changed("another app was made", true)
	told("another app was made", map[string]int{person: 3, owner: 2, admin: 2, member: 0})
	if err := service.RemoveApp(ctx, "operator_test"); err != nil {
		t.Fatal(err)
	}
	var marked bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT app_removed FROM paperboat.team_config_repositories WHERE team_id=$1`, team).Scan(&marked); err != nil || !marked {
		t.Fatalf("the team's repository is not marked: %v", err)
	}
	if _, err := service.ConnectToken(ctx, person, accessToken, NativeLinkProof{}); err != nil {
		t.Fatal(err)
	}
	changed("connected with a token again", false)
	if token, refresh := stored(); token != accessToken || refresh || rows() != before {
		t.Fatalf("the app's sign-in was kept: refresh=%t, rows %s", refresh, rows())
	}
}

// Whoever connected something with an access token hears once, about two weeks ahead, that it ends.
func TestTheEndOfAnAccessTokenIsToldOnce(t *testing.T) {
	store := panelTestStore(t)
	ctx := context.Background()
	number := time.Now().UnixNano()
	deputy := fmt.Sprintf("usr_ending_deputy_%d", number)
	person, owner, admin := fmt.Sprintf("usr_ending_%d", number), fmt.Sprintf("usr_ending_owner_%d", number), fmt.Sprintf("usr_ending_admin_%d", number)
	team := fmt.Sprintf("ending-%d", number)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, id := range []string{person, owner, admin, deputy} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$2,true,'active')`, id, id+"@example.test")
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'admin',true),($1,$4,1,'admin',true)`, team, owner, admin, deputy)
	account := func(id int64, days int, refresh []byte) {
		exec(`INSERT INTO paperboat.github_accounts(account_id,user_id,login,token_ciphertext,refresh_token_ciphertext,scopes,expires_at) VALUES($1,$2,'ana','x',$3,'{}',now()+$4*interval '1 day')`, id, person, refresh, days)
	}
	account(number, 13, nil)
	account(number+1, 20, nil)
	account(number+2, 13, []byte("x")) // renews itself
	exec(`INSERT INTO paperboat.team_config_repositories(team_id,external_repository_id,token_ciphertext,token_expires_at,display_name,clone_url,default_branch,connected_by)
 VALUES($1,'4242','x',now()+interval '10 days','acme/config','https://git.example.test/acme/config.git','main',$2)`, team, admin)
	cfg := tokenConfig()
	cfg.Mail.SMTPHost, cfg.Mail.ConsoleOrigin = "smtp.example.test", "https://app.example.test"
	service := NewService(store, audit.NewWriter(store), &FakeClient{}, cfg)
	told := func(user string, want int) {
		t.Helper()
		for range 2 {
			if err := service.NotifyTokenExpiry(ctx); err != nil {
				t.Fatal(err)
			}
		}
		var bell, mail int
		if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.announcements WHERE audience_value=$1),(SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload::text LIKE '%'||$1||'@example.test%')`, user).Scan(&bell, &mail); err != nil || bell != want || mail != want {
			t.Fatalf("%s heard %d times in the bell and %d by mail, want %d: %v", user, bell, mail, want, err)
		}
	}
	told(person, 1)
	told(admin, 1)
	told(owner, 0)
	told(deputy, 0)
	// A new token that ends soon is told again; one whose admin left goes to the owner and the other admins.
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, admin)
	exec(`UPDATE paperboat.team_config_repositories SET token_expires_at=now()+interval '11 days' WHERE team_id=$1`, team)
	told(admin, 1)
	told(owner, 1)
	told(deputy, 1)
	// So does one whose admin is suspended.
	exec(`UPDATE paperboat.team_members SET active=true WHERE team_id=$1 AND account_id=$2`, team, admin)
	exec(`UPDATE paperboat.users SET status='suspended' WHERE id=$1`, admin)
	exec(`UPDATE paperboat.team_config_repositories SET token_expires_at=now()+interval '12 days' WHERE team_id=$1`, team)
	told(admin, 1)
	told(owner, 2)
	told(deputy, 2)
}
