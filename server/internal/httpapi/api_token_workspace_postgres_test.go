package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
	"github.com/pinksaucepasta/paperboat/server/internal/recipes"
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
		Workspaces: workspace.New(store), APITokens: f.tokens, Teams: teams.NewService(store), Policy: teams.NewService(store),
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
		{http.MethodDelete, "/v1/github/connection"},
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

// A recipe's token outlives an API token: neither the token nor a pb session made from it makes or rotates one.
// Changing and revoking get past that check (here to a recipe that does not exist).
func TestAnAPITokenMakesNoRecipePostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	for _, scope := range []workspace.Scope{{ID: "personal"}, {ID: f.teams[0], TeamID: f.teams[0]}} {
		recipes := "/v1/workspaces/" + scope.ID + "/recipes"
		for name, bearer := range f.credentials(t, scope) {
			for _, route := range [][2]string{{http.MethodPost, recipes}, {http.MethodPost, recipes + "/ci/rotate"}} {
				if status, code, body := f.do(t, route[0], route[1], bearer, `{}`); status != http.StatusForbidden || code != "forbidden" || !strings.Contains(body, "Sign in to do it") {
					t.Errorf("%s: %s %s = %d %s", name, route[0], route[1], status, body)
				}
			}
			for _, route := range [][2]string{{http.MethodPut, recipes + "/ci"}, {http.MethodPost, recipes + "/ci/revoke"}} {
				if status, _, body := f.do(t, route[0], route[1], bearer, `{}`); status == http.StatusOK || strings.Contains(body, "API tokens cannot") {
					t.Errorf("%s: %s %s = %d %s", name, route[0], route[1], status, body)
				}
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
		for kind, prefix := range map[string]string{"machine": "mch_", "terminal": "umts_", "preview": "prv_", "tunnel": "tun_", "recording": "rec_"} {
			ids[kind] = prefix + uuid.NewString()
		}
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
		f.exec(t, `INSERT INTO preview_leases(id,endpoint,account_id,actor_id,owner_team_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline)
 VALUES($1,$2,$3,$3,nullif($4,''),$5,'s','foreground','http','127.0.0.1:3000','private',now()+interval '1 hour')`, ids["preview"], "https://"+strings.ReplaceAll(uuid.NewString(), "-", "")+".example.test", f.user, scope.TeamID, ids["machine"])
		endpoint := testutil.EndpointID(ids["tunnel"])
		f.exec(t, `INSERT INTO tunnels(id,account_id,owner_team_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,nullif($3,''),$1,$4,$5,$6,$2)`, ids["tunnel"], f.user, scope.TeamID, endpoint, "https://"+testutil.EndpointLabel(endpoint)+".example.test", ids["machine"])
		f.exec(t, `INSERT INTO session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at) VALUES($1,$2,$3,'m',$4,'rule',1,now())`, ids["recording"], recordings, ids["machine"], ids["terminal"])
		for pin, pinned := range scopes {
			for kind, id := range ids {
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
