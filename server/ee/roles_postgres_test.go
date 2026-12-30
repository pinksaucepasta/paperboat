package ee

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

const rolesOrigin = "https://console.example.test"

// What the console asks for, asked by a signed-in person of every team role: allowed names the roles that are answered
// (O owner, A admin, B billing admin, U auditor, M member); the others are refused (403, or 404 for what they may not know
// of). A write is a harmless one, so an allowed role may also hear that its details are wrong (4xx), but never a refusal.
// Requests whose details are checked before the role (checkout, recipes, buckets, domains) are not in the list.
var roleRequests = []struct{ method, path, body, allowed string }{
	{"GET", "/v1/teams/roles-team", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/members", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/machines", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/grants", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/invitations", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/recordings", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/recording-key", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/identity", "", "OAU"},
	{"GET", "/v1/teams/roles-team/identity/log", "", "OAU"},
	{"GET", "/v1/teams/roles-team/audit-streams", "", "OAU"},
	{"GET", "/v1/billing/workspaces/teams/roles-team", "", "OABUM"},
	{"GET", "/v1/billing/workspaces/teams/roles-team/products", "", "OABUM"},
	{"GET", "/v1/workspaces/roles-team/policy", "", "OAU"},
	{"GET", "/v1/workspaces/roles-team/policy/versions", "", "OAU"},
	{"GET", "/v1/workspaces/roles-team/tags", "", "OABUM"},
	{"GET", "/v1/workspaces/roles-team/api-tokens", "", "OABUM"},
	{"GET", "/v1/workspaces/roles-team/recipes", "", "OABUM"},
	{"GET", "/v1/workspaces/roles-team/env-vaults", "", "OABUM"},
	{"GET", "/v1/machines?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/machines/roles_machine", "", "OA"},
	{"GET", "/v1/activity?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/activity/export?workspace=roles-team&format=csv", "", "OABUM"},
	{"GET", "/v1/flows?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/flows/export?workspace=roles-team&format=csv", "", "OABUM"},
	{"GET", "/v1/usage?workspace=roles-team&start=2020-01-01T00:00:00Z&end=2020-01-02T00:00:00Z", "", "OABUM"},
	{"GET", "/v1/tunnels?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/services?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/domains?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/regions/own?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/config-sync/status?workspace=roles-team", "", "OABUM"},

	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"rename","name":"Roles"}`, "OA"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"role","account_id":"roles_extra","role":"auditor"}`, "OA"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"role","account_id":"roles_extra","role":"admin"}`, "O"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"delete","confirmation":"wrong"}`, "O"},
	{"POST", "/v1/teams/roles-team/invitations", `{"operation_id":"%s","expected_generation":0,"email":"new-%s@example.test","role":"member"}`, "OA"},
	{"POST", "/v1/teams/roles-team/machine-access", `{"operation_id":"%s","expected_generation":0,"machine_id":"roles_machine","everyone":true,"add":["terminal"]}`, "OA"},
	{"POST", "/v1/teams/roles-team/machine-grants", `{"operation_id":"%s","expected_generation":0,"machine_id":"roles_machine","audience":"all_members","capabilities":["terminal"],"active":true}`, "OA"},
	{"PUT", "/v1/teams/roles-team/identity/sso", `{"jit":false}`, "OA"},
	{"PUT", "/v1/teams/roles-team/identity/exempt", `{"account_id":"roles_nobody","exempt":true}`, "OA"},
	{"PUT", "/v1/teams/roles-team/identity/directory", `{"mapped_only":false}`, "OA"},
	{"POST", "/v1/teams/roles-team/identity/scim/tokens", ``, "OA"},
	{"DELETE", "/v1/teams/roles-team/identity/scim/tokens/none", ``, "OA"},
	{"PUT", "/v1/teams/roles-team/identity/google", `{"key":""}`, "OA"},
	{"POST", "/v1/teams/roles-team/identity/google/read", `{"confirm":false}`, "OA"},
	{"DELETE", "/v1/teams/roles-team/identity/scim", ``, "OA"},
	{"PUT", "/v1/teams/roles-team/audit-streams/https", `{"url":"not-a-url"}`, "OA"},
	{"POST", "/v1/workspaces/roles-team/policy/validate", `{"policy":"{}"}`, "OAU"},
	{"POST", "/v1/workspaces/roles-team/policy/explain", `{"src":"user:roles_owner@example.test","dst":"machine:team-box","action":"terminal"}`, "OAU"},
	{"PUT", "/v1/workspaces/roles-team/policy", `{"policy":"{","expected_version":1}`, "OA"},
	{"POST", "/v1/workspaces/roles-team/api-tokens", `{"name":"t-%s"}`, "OABUM"},
	{"PATCH", "/v1/machines/roles_machine", `{"alias":"team-box"}`, "OA"},
	{"POST", "/v1/teams/roles-team/machines", `{"operation_id":"%s","expected_generation":0,"machine_id":"roles_machine","action":"transfer_to_personal","confirmation":"wrong"}`, "OA"},
}

func TestTeamRolesOverConsoleRoutes(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to an isolated *_test database")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cfg := config.Default()
	cfg.Database = config.Database{Driver: "postgres", DSN: dsn}
	cfg.HTTP.BrowserLoginOrigin = rolesOrigin
	seed, err := db.Open(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, seed); err != nil {
		t.Fatal(err)
	}
	_ = seed.Close()
	application, err := app.New(app.Options{Edition: Edition(), Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Store().Close() })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := application.Store().SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	hash := func(value string) string { sum := sha256.Sum256([]byte(value)); return hex.EncodeToString(sum[:]) }
	roles := []struct{ letter, account, stored string }{{"O", "roles_owner", "admin"}, {"A", "roles_admin", "admin"}, {"B", "roles_billing", "billing"}, {"U", "roles_auditor", "auditor"}, {"M", "roles_member", "member"}}
	for _, account := range []string{"roles_owner", "roles_admin", "roles_billing", "roles_auditor", "roles_member", "roles_extra"} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,display_name,email_verified,status) VALUES($1,$1,$1||'@example.test',$1,true,'active')`, account)
		exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at,workos_session_id,workos_access_expires_at) VALUES('session_'||$1,$1,$2,$3,now()+interval '29 days','session_'||replace($1,'_',''),now()+interval '1 day')`, account, hash(account), hash(account+"-csrf"))
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES('roles-team','roles_owner',1)`)
	for _, role := range roles {
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES('roles-team',$1,1,$2,true)`, role.account, role.stored)
	}
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES('roles-team','roles_extra',1,'member',true)`)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:roles-team','roles-team','active',10,now()-interval '1 hour',now()+interval '1 day')`)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
		VALUES('roles_machine','roles_owner','roles-team','env_roles','team-box','linux','amd64','/workspace','online','occupied',true,ARRAY['terminal_host'],ARRAY['terminal_host'])`)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES('roles-team','machine','roles_machine','roles_owner',true) ON CONFLICT DO NOTHING`)

	var report []string
	for n, c := range roleRequests {
		line := fmt.Sprintf("%-6s %s", c.method, c.path)
		for _, role := range roles {
			operation := fmt.Sprintf("roles-%d-%s", n, strings.ToLower(role.letter))
			body := strings.ReplaceAll(c.body, "%s", operation)
			if strings.Contains(body, `"expected_generation":0`) {
				var generation int64
				if err := application.Store().SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id='roles-team'`).Scan(&generation); err != nil {
					t.Fatal(err)
				}
				body = strings.Replace(body, `"expected_generation":0`, fmt.Sprintf(`"expected_generation":%d`, generation), 1)
			}
			request := httptest.NewRequest(c.method, c.path, strings.NewReader(body))
			for _, name := range []string{auth.SessionCookieName, auth.DevSessionCookieName} {
				request.AddCookie(&http.Cookie{Name: name, Value: role.account})
			}
			for _, name := range []string{auth.CSRFCookieName, auth.DevCSRFCookieName} {
				request.AddCookie(&http.Cookie{Name: name, Value: role.account + "-csrf"})
			}
			request.Header.Set(auth.CSRFHeaderName, role.account+"-csrf")
			request.Header.Set("Origin", rolesOrigin)
			request.Header.Set("Idempotency-Key", operation)
			if body != "" {
				request.Header.Set("Content-Type", "application/json")
			}
			recorder := httptest.NewRecorder()
			application.Handler().ServeHTTP(recorder, request)
			var answer struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
			line += fmt.Sprintf("  %s:%d", role.letter, recorder.Code)
			if answer.Error.Code != "" {
				line += " " + answer.Error.Code
			}
			// Whoever hears that SCIM is off was allowed to turn it off: the role before them did.
			refused := recorder.Code == http.StatusForbidden || recorder.Code == http.StatusNotFound && answer.Error.Code != "scim_off"
			if recorder.Code == http.StatusUnauthorized || refused == strings.Contains(c.allowed, role.letter) {
				t.Errorf("%s %s as %s: %d %s, allowed roles are %s", c.method, c.path, role.account, recorder.Code, answer.Error.Code, c.allowed)
			}
		}
		report = append(report, line)
	}
	t.Logf("status by role\n%s", strings.Join(report, "\n"))
}
