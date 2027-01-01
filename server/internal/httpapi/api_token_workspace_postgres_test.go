package httpapi

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// tokenWorkspaceFixture is a person who owns two teams, and the real router.
type tokenWorkspaceFixture struct {
	store   *db.DB
	handler http.Handler
	tokens  *apitokens.Service
	user    string
	teams   [2]string
}

func newTokenWorkspaceFixture(t *testing.T, more ...func(*db.DB, *Options)) tokenWorkspaceFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := tokenWorkspaceFixture{store: store, user: "tokws_" + suffix, teams: [2]string{"tokws-a-" + suffix, "tokws-b-" + suffix}}
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, f.user)
	for _, team := range f.teams {
		f.exec(t, `INSERT INTO teams(team_id,display_name,owner_account,generation) VALUES($1,$1,$2,1)`, team, f.user)
		f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, f.user)
	}
	cfg, writer := config.Default(), audit.NewWriter(store)
	f.tokens = apitokens.New(store, writer, cfg.APITokens, "test-encryption-key-0123456789abcdef")
	devices := auth.NewDeviceService(store, writer, cfg.CLIAuth, []string{"test-api-token-session-key"})
	devices.ConfigureAuthorizationEncryptionKey("test-device-recovery-key")
	machines := usermachines.New(store, writer, usermachines.Policy{PairingLifetime: time.Minute}, nil)
	machines.ConfigureInstallationEncryption("test-installation-key")
	opts := Options{Config: cfg, Auth: auth.NewService(store, writer, nil, []string{"test-api-token-key"}, false), DeviceAuth: devices,
		Workspaces: workspace.New(store, ""), APITokens: f.tokens, Teams: teams.NewService(store), Policy: teams.NewService(store),
		Recipes: recipes.New(store, writer, nil), Machines: machines,
		GitHub: pbgithub.NewService(store, writer, &pbgithub.FakeClient{}, cfg), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, configure := range more {
		configure(store, &opts)
	}
	f.handler = NewRouter(opts)
	return f
}

func (f tokenWorkspaceFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.store.SQL().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// do returns the status, the error code and the body.
func (f tokenWorkspaceFixture) do(t *testing.T, method, path, bearer, body string) (int, string, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", fmt.Sprintf("key-%d", time.Now().UnixNano()))
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	var out ErrorResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Error.Code, rec.Body.String()
}

// credentials are an unscoped API token of ws and a pb session made from it.
func (f tokenWorkspaceFixture) credentials(t *testing.T, ws workspace.Scope) map[string]string {
	t.Helper()
	_, secret, err := f.tokens.Create(t.Context(), f.user, ws, apitokens.CreateInput{Name: "ci"}, "")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"token": secret, "pb session": f.session(t, secret)}
}

// session is the access token of a pb session made from an API token.
func (f tokenWorkspaceFixture) session(t *testing.T, secret string) string {
	t.Helper()
	status, _, body := f.do(t, http.MethodPost, "/v1/auth/api-token-sessions", secret, `{"client_label":"ci","device_type":"server","os":"linux"}`)
	var session struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &session); err != nil || session.Data.AccessToken == "" {
		t.Fatalf("session = %d %v", status, err)
	}
	return session.Data.AccessToken
}

// What a person approves in the console stays after an API token is revoked, so no token approves it: a pb sign-in
// would be a full session of the creator, a GitHub connection their account at GitHub. Nor does it disconnect GitHub.
func TestAnAPITokenApprovesNoSignInOrGitHubConnection(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	grant := authorizeDevice(t, f.handler)
	request := "/v1/auth/device/requests/" + grant.UserCode
	token := f.credentials(t, workspace.Scope{ID: "personal"})["token"]
	for _, route := range [][2]string{
		{http.MethodGet, request}, {http.MethodPost, request + "/deny"}, {http.MethodPost, request + "/approve"},
		{http.MethodPost, "/v1/github/native-links/link_1/review"}, {http.MethodPost, "/v1/github/native-links/link_1/approve"},
		{http.MethodPost, "/v1/github/native-links/link_1/cancel"}, {http.MethodPost, "/v1/github/oauth/start"}, {http.MethodPost, "/v1/github/oauth/callback"},
		{http.MethodDelete, "/v1/github/accounts/1"},
	} {
		if status, code, _ := f.do(t, route[0], route[1], token, `{}`); status != http.StatusForbidden || code != "browser_session_required" {
			t.Errorf("%s %s with an API token = %d %s", route[0], strings.Replace(route[1], grant.UserCode, "CODE", 1), status, code)
		}
	}
	pollDevice(t, f.handler, grant.DeviceCode, http.StatusBadRequest) // still pending: no session was made
}

// An unscoped API token, and a pb session made from it, acts in the token's workspace only: another workspace of its
// creator is 403 workspace_unavailable in the path, the selector and the body, and lists show the token's workspace.
func TestAnUnscopedAPITokenStaysInItsWorkspace(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	own, other := f.teams[0], f.teams[1]
	machine := "mch_" + f.user
	f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machine, f.user)
	f.exec(t, `INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,personal_auto_enabled)
 VALUES($1,$2,$1,'laptop','linux','amd64','/w','online','occupied',true,1,true)`, machine, f.user)

	for name, bearer := range f.credentials(t, workspace.Scope{ID: own, TeamID: own}) {
		for _, route := range [][3]string{
			{http.MethodGet, "/v1/teams/" + other}, {http.MethodGet, "/v1/teams/" + other + "/members"}, {http.MethodPost, "/v1/teams/" + other + "/invitations", `{}`},
			{http.MethodGet, "/v1/workspaces/" + other + "/policy"}, {http.MethodPut, "/v1/workspaces/" + other + "/policy", `{}`},
			{http.MethodGet, "/v1/workspaces/" + other + "/recipes"}, {http.MethodPost, "/v1/workspaces/personal/recipes", `{}`},
			{http.MethodGet, "/v1/workspaces/personal/api-tokens"}, {http.MethodGet, "/v1/machines?workspace=" + other},
			{http.MethodPost, "/v1/machine-enrollments", `{"workspace":"` + other + `"}`}, {http.MethodPost, "/v1/machine-enrollments", `{"workspace":"personal"}`},
		} {
			if status, code, body := f.do(t, route[0], route[1], bearer, route[2]); status != http.StatusForbidden || code != "workspace_unavailable" {
				t.Errorf("%s: %s %s %s = %d %s", name, route[0], route[1], route[2], status, body)
			}
		}
		for _, path := range []string{"/v1/teams/" + own, "/v1/workspaces/" + own + "/policy", "/v1/workspaces/" + own + "/recipes", "/v1/machines?workspace=" + own} {
			if status, _, body := f.do(t, http.MethodGet, path, bearer, ""); status != http.StatusOK {
				t.Errorf("%s: GET %s = %d %s", name, path, status, body)
			}
		}
		if status, _, body := f.do(t, http.MethodGet, "/v1/machines", bearer, ""); status != http.StatusOK || strings.Contains(body, machine) {
			t.Errorf("%s: a team's token lists its creator's own machine: %d %s", name, status, body)
		}
		if status, _, body := f.do(t, http.MethodPost, "/v1/machine-enrollments", bearer, `{}`); status != http.StatusCreated {
			t.Errorf("%s: enrollment = %d %s", name, status, body)
		}
	}
	var joining, all int
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FILTER (WHERE workspace_team_id=$2),count(*) FROM user_machine_pairings WHERE bootstrap_owner_account=$1`, f.user, own).Scan(&joining, &all); err != nil {
		t.Fatal(err)
	}
	if joining != 2 || all != 2 {
		t.Errorf("%d of %d enrollments join the token's workspace, want 2 of 2", joining, all)
	}
	for name, bearer := range f.credentials(t, workspace.Scope{ID: "personal"}) {
		if status, code, body := f.do(t, http.MethodGet, "/v1/teams/"+own, bearer, ""); status != http.StatusForbidden || code != "workspace_unavailable" {
			t.Errorf("%s: a personal token reads a team = %d %s", name, status, body)
		}
		if status, _, body := f.do(t, http.MethodGet, "/v1/machines", bearer, ""); status != http.StatusOK || !strings.Contains(body, machine) {
			t.Errorf("%s: a personal token does not list its creator's machine: %d %s", name, status, body)
		}
	}
}

// A recipe's token outlives an API token: neither the token nor a pb session made from it makes, changes or rotates one.
// Revoking gets past that check (here to a recipe that does not exist).
func TestAnAPITokenMakesNoRecipePostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	for _, scope := range []workspace.Scope{{ID: "personal"}, {ID: f.teams[0], TeamID: f.teams[0]}} {
		recipes := "/v1/workspaces/" + scope.ID + "/recipes"
		for name, bearer := range f.credentials(t, scope) {
			for _, route := range [][2]string{{http.MethodPost, recipes}, {http.MethodPut, recipes + "/ci"}, {http.MethodPost, recipes + "/ci/rotate"}} {
				if status, code, body := f.do(t, route[0], route[1], bearer, `{}`); status != http.StatusForbidden || code != "forbidden" || !strings.Contains(body, "Sign in to do it") {
					t.Errorf("%s: %s %s = %d %s", name, route[0], route[1], status, body)
				}
			}
			if status, _, body := f.do(t, http.MethodPost, recipes+"/ci/revoke", bearer, `{}`); status == http.StatusOK || strings.Contains(body, "API tokens cannot") {
				t.Errorf("%s: revoke = %d %s", name, status, body)
			}
		}
	}
}

// An id of another workspace of its creator answers an unscoped API token, and a pb session made from it, like one that
// does not exist, on every kind of thing a path names.
func TestAnUnscopedAPITokenSeesNoIDOfAnotherWorkspace(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	devices := auth.NewDeviceService(f.store, audit.NewWriter(f.store), config.Default().CLIAuth, []string{"test-key"})
	scopes := map[string]workspace.Scope{"personal": {ID: "personal"}}
	for _, team := range f.teams {
		scopes[team] = workspace.Scope{ID: team, TeamID: team}
	}
	personal := map[string]string{} // the ids of the things in Personal
	for in, scope := range scopes {
		ids := map[string]string{}
		for kind, prefix := range map[string]string{"machine": "mch_", "terminal": "umts_", "tunnel": "tun_", "recording": "rec_"} {
			ids[kind] = prefix + uuid.NewString()
		}
		temporary := "tun_" + uuid.NewString()
		if in == "personal" {
			personal = ids
		}
		recordings := scope.TeamID
		if recordings == "" {
			recordings = "personal:" + f.user
		}
		f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, ids["machine"], f.user)
		f.exec(t, `INSERT INTO user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,personal_auto_enabled,configured_capabilities)
 VALUES($1,$2,nullif($3,''),$1,$4,'linux','amd64','/w','online','occupied',true,1,true,'{terminal_host}')`, ids["machine"], f.user, scope.TeamID, "computer")
		f.exec(t, `INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state) VALUES($1,$2,$3,nullif($4,''),'shell','open','running')`, ids["terminal"], ids["machine"], f.user, scope.TeamID)
		testutil.LeasedTunnel{ID: temporary, Host: strings.ReplaceAll(uuid.NewString(), "-", "") + ".example.test", Account: f.user, Team: scope.TeamID, Machine: ids["machine"], AccessMode: "private"}.Insert(t, f.store.SQL())
		endpoint := testutil.EndpointID(ids["tunnel"])
		f.exec(t, `INSERT INTO tunnels(id,account_id,owner_team_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,nullif($3,''),$1,$4,$5,$6,$2)`, ids["tunnel"], f.user, scope.TeamID, endpoint, "https://"+testutil.EndpointLabel(endpoint)+".example.test", ids["machine"])
		f.exec(t, `INSERT INTO session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at) VALUES($1,$2,$3,'m',$4,'rule',1,now())`, ids["recording"], recordings, ids["machine"], ids["terminal"])
		for pin, pinned := range scopes {
			for _, item := range append(slices.Collect(maps.Keys(ids)), "") {
				kind, id := item, ids[item]
				if item == "" {
					kind, id = "tunnel", temporary
				}
				if sees, err := devices.CredentialSees(workspace.WithPin(t.Context(), pinned), f.user, kind, id); err != nil || sees != (pin == in) {
					t.Errorf("a request pinned to %s sees the %s of %s = %v %v", pin, kind, in, sees, err)
				}
			}
		}
	}
	// A phone is its person's own machine: in Personal, in no team.
	phone := "machine_" + uuid.NewString()
	f.exec(t, `INSERT INTO phones(id,user_id,installation_hash,name,os,created_at) VALUES($1,$2,$1,'phone','ios',now())`, phone, f.user)
	for pin, pinned := range scopes {
		if sees, err := devices.CredentialSees(workspace.WithPin(t.Context(), pinned), f.user, "machine", phone); err != nil || sees != (pin == "personal") {
			t.Errorf("a request pinned to %s sees the person's phone = %v %v", pin, sees, err)
		}
	}
	// Through the router: the direct token on a console route, and both on a machine.
	for name, bearer := range f.credentials(t, scopes["personal"]) {
		if status, _, body := f.do(t, http.MethodGet, "/v1/machines/"+personal["machine"], bearer, ""); status != http.StatusOK {
			t.Errorf("%s: own machine = %d %s", name, status, body)
		}
		if name == "token" {
			if status, _, body := f.do(t, http.MethodGet, "/v1/terminal-sessions/"+personal["terminal"]+"/code-access", bearer, ""); status != http.StatusOK {
				t.Errorf("own terminal's code access = %d %s", status, body)
			}
		}
	}
	for name, bearer := range f.credentials(t, scopes[f.teams[0]]) {
		if status, _, body := f.do(t, http.MethodGet, "/v1/machines/"+personal["machine"], bearer, ""); status != http.StatusNotFound {
			t.Errorf("%s: another workspace's machine = %d %s", name, status, body)
		}
		if name == "token" {
			if status, _, body := f.do(t, http.MethodGet, "/v1/terminal-sessions/"+personal["terminal"]+"/code-access", bearer, ""); status != http.StatusNotFound {
				t.Errorf("another workspace's terminal's code access = %d %s", status, body)
			}
		}
	}
}

// What is its person's own, in no team, is not for a team's token or a pb session made from it: personal ENV, sign-ins, repositories,
// invitations, phones and other workspaces. A personal token keeps them.
func TestATeamTokenReachesNothingOfItsPersonsAccount(t *testing.T) {
	f := newTokenWorkspaceFixture(t, func(store *db.DB, o *Options) {
		o.EnvironmentVariables = environment.NewService(store, "http://127.0.0.1:8080")
		inbox, err := teaminbox.New(store, config.Default().Access.FileTransfer)
		if err != nil {
			t.Fatal(err)
		}
		o.TeamInbox = inbox
		o.ConfigAssignments = controlplane.NewConfigAssignmentService(store, audit.NewWriter(store), "")
	})
	own, other := f.teams[0], f.teams[1]
	document, phone, signIn := "sha256:"+strings.Repeat("a", 64), "machine_"+uuid.NewString(), "session_"+uuid.NewString()
	f.exec(t, `INSERT INTO environment_password_vaults(account_id,generation,document_id,envelope) VALUES($1,1,$2,'sealed')`, f.user, document)
	f.exec(t, `INSERT INTO environment_vault_scopes(workspace_id,owner_kind,owner_id,machine_id,key_epoch,revision,document_id,envelope,writer_public) VALUES('personal','personal',$1,'',1,1,$2,decode('01','hex'),decode(repeat('13',32),'hex'))`, f.user, document)
	f.exec(t, `INSERT INTO phones(id,user_id,installation_hash,name,os,created_at) VALUES($1,$2,$1,'phone','ios',now())`, phone, f.user)
	f.exec(t, `INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat','laptop','desktop','linux','{machines:connect}','active',now(),now())`, signIn, f.user)
	f.exec(t, `INSERT INTO control_config_repositories(id,owner_user_id,provider,external_ref,display_name) VALUES($1,$2,'github',$1,'dotfiles')`, "repo_own_"+f.user, f.user)
	f.exec(t, `INSERT INTO control_config_repositories(id,owner_user_id,provider,external_ref,display_name,authorization_ref,credential_capability) VALUES($1,$2,'github',$1,'team-files',$3,'team_repository')`, "repo_team_"+f.user, f.user, own)

	scope := "/v1/environment/scopes/personal/" + f.user
	for name, bearer := range f.credentials(t, workspace.Scope{ID: own, TeamID: own}) {
		for _, route := range [][3]string{
			{http.MethodGet, "/v1/team-inbox/policy"},
			{http.MethodPut, "/v1/environment-vault", `{"envelope":"AQ"}`}, {http.MethodPost, "/v1/environment-vault/reset", `{}`}, {http.MethodPost, "/v1/environment/rotate-personal", `{}`},
			{http.MethodGet, "/v1/machines/overview"},
			{http.MethodGet, "/v1/auth/cli-client-sessions"}, {http.MethodDelete, "/v1/auth/cli-client-sessions/" + signIn}, {http.MethodPost, "/v1/auth/cli-client-sessions/revoke-others", `{}`},
			{http.MethodGet, "/v1/config-repositories/candidates"}, {http.MethodPost, "/v1/config-repositories", `{}`}, {http.MethodDelete, "/v1/config-repositories/repo_own_" + f.user}, {http.MethodGet, "/v1/config-sync/team-requests"},
			{http.MethodGet, "/v1/github/repositories"}, {http.MethodPost, "/v1/team-invitations/invite_1/accept", `{}`}, {http.MethodPost, "/v1/team-invitations/invite_1/decline", `{}`},
		} {
			if status, code, body := f.do(t, route[0], route[1], bearer, route[2]); status != http.StatusForbidden || code != "workspace_unavailable" {
				t.Errorf("%s: %s %s = %d %s", name, route[0], route[1], status, body)
			}
		}
		for path, hidden := range map[string]string{scope: document, scope + "/records": `"workspace_id":"personal"`, "/v1/environment/records": `"workspace_id":"personal"`, "/v1/workspaces": other, "/v1/teams": other, "/v1/config-repositories": "dotfiles"} {
			if status, _, body := f.do(t, http.MethodGet, path, bearer, ""); status >= 500 || strings.Contains(body, hidden) {
				t.Errorf("%s: GET %s = %d %s", name, path, status, body)
			}
		}
		// The sealed vault and the team keys open the team's ENV; this person has no vault that opens, so the service answers.
		for _, route := range [][3]string{{http.MethodGet, "/v1/environment-vault"}, {http.MethodGet, "/v1/environment/grants"}, {http.MethodPost, "/v1/environment/grants/" + document + "/ack", `{"vault_document_id":"` + document + `"}`}} {
			if _, code, body := f.do(t, route[0], route[1], bearer, route[2]); code == "workspace_target_conflict" || code == "workspace_unavailable" {
				t.Errorf("%s: %s %s = %s", name, route[0], route[1], body)
			}
		}
		// The team's own stay.
		for path, shown := range map[string]string{"/v1/workspaces": own, "/v1/teams": own, "/v1/config-repositories": "team-files", "/v1/team-invitations": `"items":[]`, "/v1/environment/scopes": `"scopes":[]`, "/v1/machines/summary": "data"} {
			if status, _, body := f.do(t, http.MethodGet, path, bearer, ""); status != http.StatusOK || !strings.Contains(body, shown) {
				t.Errorf("%s: GET %s = %d %s", name, path, status, body)
			}
		}
	}
	for name, bearer := range f.credentials(t, workspace.Scope{ID: "personal"}) {
		for path, shown := range map[string]string{"/v1/environment/scopes": document, scope: document, "/v1/workspaces": other, "/v1/teams": other, "/v1/config-repositories": "dotfiles", "/v1/auth/cli-client-sessions": signIn, "/v1/machines/overview": "data"} {
			if status, _, body := f.do(t, http.MethodGet, path, bearer, ""); status != http.StatusOK || !strings.Contains(body, shown) {
				t.Errorf("personal %s: GET %s = %d %s", name, path, status, body)
			}
		}
	}
	// An install line of another workspace is neither read nor renewed.
	devices := auth.NewDeviceService(f.store, audit.NewWriter(f.store), config.Default().CLIAuth, []string{"test-key"})
	for _, team := range []string{own, ""} {
		pin := workspace.Scope{ID: "personal"}
		if team != "" {
			pin = workspace.Scope{ID: team, TeamID: team}
		}
		_, secret, err := f.tokens.Create(t.Context(), f.user, pin, apitokens.CreateInput{Name: "enroll"}, "")
		if err != nil {
			t.Fatal(err)
		}
		if status, _, body := f.do(t, http.MethodPost, "/v1/machine-enrollments", secret, `{}`); status != http.StatusCreated {
			t.Fatalf("enrollment = %d %s", status, body)
		}
		var id string
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT id FROM user_machine_pairings WHERE bootstrap_owner_account=$1 AND coalesce(workspace_team_id,'')=$2`, f.user, team).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if sees, err := devices.CredentialSees(workspace.WithPin(t.Context(), workspace.Scope{ID: own, TeamID: own}), f.user, "enrollment", id); err != nil || sees != (team == own) {
			t.Errorf("a team's token sees the install line of %q = %v %v", team, sees, err)
		}
	}
	// A phone is its person's own machine, on every route that names it.
	for _, team := range []string{own, ""} {
		pin := workspace.Scope{ID: "personal"}
		if team != "" {
			pin = workspace.Scope{ID: team, TeamID: team}
		}
		r := httptest.NewRequestWithContext(workspace.WithPin(t.Context(), pin), http.MethodPost, "/v1/apps/x/file-transfer-descriptor", nil)
		r.SetPathValue("app_id", phone)
		if !holdToCredential(httptest.NewRecorder(), r, f.user, devices) || (r.PathValue("app_id") == phone) != (team == "") {
			t.Errorf("a request pinned to %s sees the phone %v", pin.ID, r.PathValue("app_id") == phone)
		}
	}
}

// A computer set up with a team's token joins that team, and the token sets up none of its person's own again.
func TestATeamTokenSetsUpMachinesInItsTeam(t *testing.T) {
	f := newTokenWorkspaceFixture(t, func(store *db.DB, o *Options) {
		o.Machines = usermachines.New(store, audit.NewWriter(store), usermachines.Policy{PairingLifetime: time.Minute, AllowedPlatforms: []string{"linux"}}, planlimits.Everything{})
		o.Machines.ConfigureInstallationEncryption("test-installation-key")
		o.Machines.ConfigureMachineControl(nil, "https://api.example.test")
		if err := o.Machines.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
			t.Fatal(err)
		}
	})
	own := f.teams[0]
	setup := func(bearer, alias, key string) (int, string, string) {
		t.Helper()
		status, code, body := f.do(t, http.MethodPost, "/v1/machines/setup", bearer, `{"alias":"`+alias+`","platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+key+`","runtime_versions":{"pb":"test"}}`)
		var out struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(body), &out)
		return status, code, out.Data.ID
	}
	newKey := func() string {
		pub, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(pub)
	}
	teamOf := func(id string) (team string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT coalesce(owner_team_id,'') FROM user_machines WHERE id=$1`, id).Scan(&team); err != nil {
			t.Fatal(err)
		}
		return team
	}
	personal, team := f.credentials(t, workspace.Scope{ID: "personal"})["pb session"], f.credentials(t, workspace.Scope{ID: own, TeamID: own})["pb session"]
	laptopKey, serverKey := newKey(), newKey()
	status, code, laptop := setup(personal, "laptop", laptopKey)
	if status != http.StatusOK {
		t.Fatalf("a personal token's machine = %d %s", status, code)
	}
	if in := teamOf(laptop); in != "" {
		t.Fatalf("a personal token's machine is of team %q", in)
	}
	if status, code, _ := setup(team, "renamed", laptopKey); status != http.StatusForbidden || code != "workspace_unavailable" {
		t.Errorf("a team's token sets up its person's laptop again = %d %s", status, code)
	}
	status, code, server := setup(team, "server", serverKey)
	if status != http.StatusOK {
		t.Fatalf("a team token's machine = %d %s", status, code)
	}
	if in := teamOf(server); in != own {
		t.Fatalf("a team token's machine is of team %q", in)
	}
	// Its name is free in the team, whatever its person's own machines are called; a name taken there gets a number.
	if status, code, _ = setup(personal, "worker", newKey()); status != http.StatusOK {
		t.Fatalf("a personal worker = %d %s", status, code)
	}
	for _, want := range []string{"worker", "worker-1"} {
		status, code, id := setup(team, "worker", newKey())
		var alias string
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT alias FROM user_machines WHERE id=$1`, id).Scan(&alias); err != nil || status != http.StatusOK || alias != want || teamOf(id) != own {
			t.Errorf("a team's worker = %d %s, named %q, want %q: %v", status, code, alias, want, err)
		}
	}
	if status, code, again := setup(team, "server", serverKey); status != http.StatusOK || again != server {
		t.Errorf("the same setup again = %d %s", status, code)
	}
	// Finishing the setup: the session's own machine, not the laptop.
	devices := auth.NewDeviceService(f.store, audit.NewWriter(f.store), config.Default().CLIAuth, []string{"test-key"})
	for id, kept := range map[string]bool{server: true, laptop: false} {
		r := httptest.NewRequestWithContext(workspace.WithPin(t.Context(), workspace.Scope{ID: own, TeamID: own}), http.MethodPost, "/v1/machines/x/machine-installations", nil)
		r.SetPathValue("machine_id", id)
		if !holdToCredential(httptest.NewRecorder(), r, f.user, devices, server) || (r.PathValue("machine_id") == id) != kept {
			t.Errorf("a team's session finishes the setup of %s = %v", id, !kept)
		}
	}
	// Naming the laptop as the computer the token signs in on does not make it the session's own.
	_, secret, err := f.tokens.Create(t.Context(), f.user, workspace.Scope{ID: own, TeamID: own}, apitokens.CreateInput{Name: "named"}, "")
	if err != nil {
		t.Fatal(err)
	}
	for id, bound := range map[string]int{laptop: 0, server: 1} {
		if status, code, _ := f.do(t, http.MethodPost, "/v1/auth/api-token-sessions", secret, `{"client_label":"named","device_type":"server","os":"linux","enrolled_machine_id":"`+id+`"}`); status >= 300 {
			t.Fatalf("session on %s = %d %s", id, status, code)
		}
		var count int
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM cli_client_sessions WHERE client_label='named' AND user_id=$1 AND user_machine_id=$2`, f.user, id).Scan(&count); err != nil || count != bound {
			t.Errorf("sessions of a team's token signed in on %s = %d, want %d: %v", id, count, bound, err)
		}
	}
	// An install command made with the token adds the team's own machine too; one its person makes adds theirs, shared.
	// The fixture hands out no installation, so a machine that was added answers machine_provisioning_unavailable.
	pair := func(bearer, body, alias, key, replaces string) (string, string) {
		t.Helper()
		status, _, answer := f.do(t, http.MethodPost, "/v1/machine-enrollments", bearer, body)
		var link struct {
			Data struct {
				Token string `json:"bootstrap_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(answer), &link); err != nil || link.Data.Token == "" {
			t.Fatalf("install command = %d %v", status, err)
		}
		_, code, _ := f.do(t, http.MethodPost, "/v1/machines/pairings", "", `{"enrollment_token":"`+link.Data.Token+`","verifier":"verifier-`+uuid.NewString()+`","alias":"`+alias+`","platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+key+`","replaces_machine_id":"`+replaces+`"}`)
		var id string
		_ = f.store.SQL().QueryRowContext(t.Context(), `SELECT id FROM user_machines WHERE public_identity_key=$1`, key).Scan(&id)
		return code, id
	}
	const added = "machine_provisioning_unavailable"
	if code, id := pair(team, `{}`, "linked", newKey(), ""); code != added || id == "" || teamOf(id) != own {
		t.Errorf("a machine paired with a team token's command = %s %q", code, id)
	}
	if code, id := pair(personal, `{}`, "linked", newKey(), ""); code != added || id == "" || teamOf(id) != "" {
		t.Errorf("a machine paired with a personal token's command = %s %q", code, id)
	}
	if code, _ := pair(team, `{}`, "laptop", laptopKey, ""); code != "workspace_unavailable" || teamOf(laptop) != "" {
		t.Errorf("a team token's command pairs its person's laptop again = %s", code)
	}
	// Nor does it take the place of a removed machine of theirs.
	f.exec(t, `UPDATE user_machines SET state='disconnected' WHERE id=$1`, laptop)
	if code, id := pair(team, `{}`, "laptop", newKey(), laptop); code != added || id == "" || teamOf(id) != own {
		t.Errorf("a team token's command that names the person's old laptop = %s %q", code, id)
	}
	var state string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT state FROM user_machines WHERE id=$1 AND deleted_at IS NULL`, laptop).Scan(&state); err != nil || state != "disconnected" {
		t.Errorf("the person's old laptop is %q: %v", state, err)
	}
	// Who may not move a machine into the team adds none with its token either, and nothing is left behind.
	member, boss := f.teams[1], "boss_"+f.user
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, boss)
	f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, member, boss)
	members := f.credentials(t, workspace.Scope{ID: member, TeamID: member})["pb session"]
	if status, code, _ := setup(members, "prod", newKey()); status != http.StatusOK {
		t.Fatalf("the owner's prod = %d %s", status, code)
	}
	f.exec(t, `UPDATE teams SET owner_account=$2 WHERE team_id=$1`, member, boss)
	key := newKey()
	// The name is taken in the team, which the answer does not tell.
	if status, code, _ := f.do(t, http.MethodPost, "/v1/machines/setup", members, `{"alias":"prod","alias_explicit":true,"platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+key+`","runtime_versions":{"pb":"test"}}`); status != http.StatusForbidden || code != "forbidden" {
		t.Errorf("a plain member's team token adds a machine = %d %s", status, code)
	}
	if status, code, _ := f.do(t, http.MethodPost, "/v1/machine-enrollments", members, `{}`); status != http.StatusForbidden || code != "forbidden" {
		t.Errorf("a plain member's team token makes an install command = %d %s", status, code)
	}
	var left int
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM user_machines WHERE public_identity_key=$1`, key).Scan(&left); err != nil || left != 0 {
		t.Errorf("the refused setup left %d machines: %v", left, err)
	}
}

// A machine that its person only shares with the team stays theirs: the team's token does not set it up again or sign in as
// it. One that left the team is out of reach of the session that set it up.
func TestATeamTokenManagesOnlyTheTeamsOwnMachine(t *testing.T) {
	w := newCredentialWorld(t)
	f, team := w.f, w.f.teams[0]
	var key string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT public_identity_key FROM user_machines WHERE id=$1`, w.laptop).Scan(&key); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, w.laptop, f.user)
	setup := func(bearer, alias, key string) (int, string) {
		status, code, _ := f.do(t, http.MethodPost, "/v1/machines/setup", bearer, `{"alias":"`+alias+`","alias_explicit":true,"platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+key+`","runtime_versions":{"pb":"test"}}`)
		return status, code
	}
	o := w.origin(bySession)
	if status, code := setup(o.bearer, "renamed", key); status != http.StatusForbidden || code != "workspace_unavailable" {
		t.Errorf("sets up its person's shared laptop again = %d %s", status, code)
	}
	if status, code, _ := f.do(t, http.MethodPost, "/v1/machines/"+w.laptop+"/machine-installations", o.bearer, `{"verifier":"verifier-`+uuid.NewString()+`","public_identity_key":"`+key+`","installation_generation":1}`); status != http.StatusNotFound && status != http.StatusConflict {
		t.Errorf("installation of the shared laptop = %d %s", status, code)
	}
	// This one asks for a proof of the machine's key first, so the check is called itself.
	pinned := workspace.WithPin(auth.WithAPIToken(t.Context(), o.id), workspace.Scope{ID: team, TeamID: team})
	r := httptest.NewRequestWithContext(pinned, http.MethodPost, "/v1/machines/x/control-credentials", nil)
	r.SetPathValue("machine_id", w.laptop)
	devices := auth.NewDeviceService(f.store, audit.NewWriter(f.store), config.Default().CLIAuth, []string{"test-key"})
	if !holdToCredential(httptest.NewRecorder(), r, f.user, devices, w.laptop) || r.PathValue("machine_id") == w.laptop {
		t.Error("a session of a team's token gets control credentials of the shared laptop")
	}
	// Its connections need its own certificate, whichever machine it runs on.
	r = httptest.NewRequestWithContext(pinned, http.MethodGet, "/v1/endpoints/x/certificates/1", nil)
	r.SetPathValue("endpoint_id", "cli_own")
	if !holdToCredential(httptest.NewRecorder(), r, f.user, devices, w.laptop, "cli_own") || r.PathValue("endpoint_id") != "cli_own" {
		t.Error("a session of a team's token does not see its own certificate")
	}
	_, secret, err := f.tokens.Create(t.Context(), f.user, workspace.Scope{ID: team, TeamID: team}, apitokens.CreateInput{Name: "bind"}, "")
	if err != nil {
		t.Fatal(err)
	}
	w.must(http.MethodPost, "/v1/auth/api-token-sessions", secret, `{"client_label":"bind","device_type":"server","os":"linux","enrolled_machine_id":"`+w.laptop+`"}`)
	var bound int
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM cli_client_sessions WHERE user_id=$1 AND user_machine_id=$2`, f.user, w.laptop).Scan(&bound); err != nil || bound != 0 {
		t.Errorf("%d sessions of a team's token are signed in on the shared laptop: %v", bound, err)
	}

	serverKey := newMachineKey(t)
	if status, code := setup(o.bearer, "server", serverKey); status != http.StatusOK {
		t.Fatalf("setup = %d %s", status, code)
	}
	var server string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT id FROM user_machines WHERE public_identity_key=$1`, serverKey).Scan(&server); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE cli_client_sessions SET user_machine_id=$2 WHERE api_token_id=$1`, o.id, server)
	rename := func() int {
		status, _, _ := f.do(t, http.MethodPatch, "/v1/machines/"+server, o.bearer, `{"alias":"mine"}`)
		return status
	}
	if status := rename(); status != http.StatusOK {
		t.Fatalf("renames the team's own machine = %d", status)
	}
	f.exec(t, `UPDATE user_machines SET owner_team_id=NULL WHERE id=$1`, server)
	f.exec(t, `UPDATE team_resource_bindings SET active=false WHERE resource_id=$1`, server)
	if status := rename(); status != http.StatusNotFound {
		t.Errorf("renames a machine that left the team = %d", status)
	}
}

// Setup runs again after a serialization failure, with the name that was asked for: "worker" is free in the team although the
// person has a worker of their own.
func TestASetupThatRunsAgainKeepsTheNameAskedFor(t *testing.T) {
	w := newCredentialWorld(t)
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	w.f.exec(t, `UPDATE user_machines SET alias='worker' WHERE id=$1`, w.laptop)
	w.f.exec(t, `CREATE SEQUENCE setup_again_`+suffix)
	w.f.exec(t, `CREATE FUNCTION setup_again_`+suffix+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.owner_user_id='`+w.f.user+`' AND nextval('paperboat.setup_again_`+suffix+`')=1 THEN RAISE EXCEPTION 'again' USING ERRCODE='40001'; END IF; RETURN NEW; END $$`)
	w.f.exec(t, `CREATE TRIGGER setup_again_`+suffix+` BEFORE INSERT ON control_environments FOR EACH ROW EXECUTE FUNCTION setup_again_`+suffix+`()`)
	t.Cleanup(func() {
		_, _ = w.f.store.SQL().Exec(`DROP FUNCTION IF EXISTS setup_again_` + suffix + `() CASCADE`)
		_, _ = w.f.store.SQL().Exec(`DROP SEQUENCE IF EXISTS setup_again_` + suffix)
	})
	key := newMachineKey(t)
	w.must(http.MethodPost, "/v1/machines/setup", w.origin(bySession).bearer, `{"alias":"worker","alias_explicit":true,"platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+key+`","runtime_versions":{"pb":"test"}}`)
	var alias string
	var runs int
	if err := w.f.store.SQL().QueryRowContext(t.Context(), `SELECT alias,(SELECT last_value FROM setup_again_`+suffix+`) FROM user_machines WHERE public_identity_key=$1`, key).Scan(&alias, &runs); err != nil || alias != "worker" || runs != 2 {
		t.Errorf("named %q after %d runs: %v", alias, runs, err)
	}
}
