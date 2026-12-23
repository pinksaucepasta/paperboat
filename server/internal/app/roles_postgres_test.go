package app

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

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

const rolesOrigin = "https://console.example.test"

// What the console asks for, asked by a signed-in person of every team role: allowed names the roles that are answered
// (O owner, A admin, B billing admin, U auditor, M member); the others are refused (403, or 404 for what they may not know
// of). A write is a harmless one, so an allowed role may also hear that its details are wrong (4xx), but never a refusal.
var roleRequests = []struct{ method, path, body, allowed string }{
	{"GET", "/v1/teams/roles-team", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/members", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/machines", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/grants", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/invitations", "", "OA"},
	{"GET", "/v1/teams/roles-team/recordings", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/recording-key", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/config-default", "", "OABUM"},
	{"GET", "/v1/teams/roles-team/identity", "", "OAU"},
	{"GET", "/v1/teams/roles-team/bucket", "", "OA"},
	{"GET", "/v1/teams/roles-team/receipt-smtp", "", "OA"},
	{"GET", "/v1/teams/roles-team/audit-streams", "", "OAU"},
	{"GET", "/v1/environment/teams/roles-team", "", "OABUM"},
	{"GET", "/v1/billing/workspaces/teams/roles-team", "", "OABUM"},
	{"GET", "/v1/billing/workspaces/teams/roles-team/products", "", "OB"},
	{"GET", "/v1/billing/workspaces/teams/roles-team/seats/preview?quantity=8", "", "OB"},
	{"GET", "/v1/workspaces/roles-team/policy", "", "OAU"},
	{"GET", "/v1/workspaces/roles-team/policy/versions", "", "OAU"},
	{"GET", "/v1/workspaces/roles-team/tags", "", "OABUM"},
	{"GET", "/v1/workspaces/roles-team/api-tokens", "", "OABUM"},
	{"GET", "/v1/workspaces/roles-team/recipes", "", "OABUM"},
	{"GET", "/v1/workspaces/roles-team/env-vaults", "", "OABUM"},
	{"GET", "/v1/machines?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/machines/roles_machine", "", "OABUM"},
	{"GET", "/v1/activity?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/activity/export?workspace=roles-team&format=csv", "", "OAU"},
	{"GET", "/v1/flows?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/flows/export?workspace=roles-team&format=csv", "", "OAU"},
	{"GET", "/v1/usage?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/previews?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/tunnels?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/services?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/domains?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/regions/own?workspace=roles-team", "", "OABUM"},
	{"GET", "/v1/config-sync/status?workspace=roles-team", "", "OABUM"},

	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"rename","name":"Roles"}`, "OA"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"machine_approval","approve_new_machines":true}`, "OA"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"role","account_id":"roles_extra","role":"auditor"}`, "OA"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"role","account_id":"roles_extra","role":"admin"}`, "O"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"transfer","account_id":"roles_nobody"}`, "O"},
	{"POST", "/v1/teams/roles-team/actions", `{"operation_id":"%s","expected_generation":0,"action":"delete","confirmation":"wrong"}`, "O"},
	{"POST", "/v1/teams/roles-team/invitations", `{"operation_id":"%s","expected_generation":0,"email":"new-%s@example.test","role":"member"}`, "OA"},
	{"POST", "/v1/teams/roles-team/machine-grants", `{"operation_id":"%s","expected_generation":0,"machine_id":"roles_machine","audience":"all_members","capabilities":["terminal"],"active":true}`, "OA"},
	{"PUT", "/v1/teams/roles-team/recording-settings", `{"manual_start":"admins"}`, "OA"},
	{"PUT", "/v1/teams/roles-team/receipt-smtp", `{"host":"","port":465,"username":"","password":"","from_address":"","tls_mode":"implicit","generation":0}`, "OA"},
	{"DELETE", "/v1/teams/roles-team/config-default", "", "OA"},
	{"PUT", "/v1/teams/roles-team/bucket", `{"endpoint":"","region":"","bucket":"","prefix":"","path_style":false,"access_key_id":""}`, "OA"},
	{"POST", "/v1/teams/roles-team/identity/portal", `{"intent":"sso"}`, "OA"},
	{"PUT", "/v1/teams/roles-team/identity/sso", `{"jit":false}`, "OA"},
	{"PUT", "/v1/teams/roles-team/identity/exempt", `{"account_id":"roles_nobody","exempt":true}`, "OA"},
	{"PUT", "/v1/teams/roles-team/identity/directory", `{"mapped_only":false}`, "OA"},
	{"PUT", "/v1/teams/roles-team/audit-streams/https", `{"url":"not-a-url"}`, "OA"},
	{"DELETE", "/v1/teams/roles-team/audit-streams/https", "", "OA"},
	{"POST", "/v1/billing/workspaces/teams/roles-team/portal", `{"return_url":"https://console.example.test/billing"}`, "OB"},
	{"POST", "/v1/billing/workspaces/teams/roles-team/checkout", `{"product_code":"none","success_url":"https://console.example.test/billing","cancel_url":"https://console.example.test/billing","product_version":1,"terms_version":"x"}`, "OB"},
	{"POST", "/v1/billing/workspaces/teams/roles-team/topups", `{"product_code":"none","product_version":1,"quantity":1,"success_url":"https://console.example.test/billing","cancel_url":"https://console.example.test/billing","terms_version":"x"}`, "OB"},
	{"POST", "/v1/billing/workspaces/teams/roles-team/seats", `{"quantity":0}`, "OB"},
	{"PUT", "/v1/billing/workspaces/teams/roles-team/addon", `{"addon":"sso","accept_refund_policy":false}`, "OB"},
	{"POST", "/v1/workspaces/roles-team/policy/validate", `{"policy":"{}"}`, "OAU"},
	{"POST", "/v1/workspaces/roles-team/policy/explain", `{"src":"user:roles_owner@example.test","dst":"machine:team-box","action":"terminal"}`, "OAU"},
	{"PUT", "/v1/workspaces/roles-team/policy", `{"policy":"{","expected_version":1}`, "OA"},
	{"POST", "/v1/workspaces/roles-team/policy/restore", `{"version":999,"expected_version":1}`, "OA"},
	{"PUT", "/v1/workspaces/roles-team/machines/roles_machine/tags", `{"tags":[],"policy_version":999}`, "OA"},
	{"POST", "/v1/workspaces/roles-team/api-tokens", `{"name":"t-%s"}`, "OABUM"},
	{"POST", "/v1/workspaces/roles-team/recipes", `{"source":""}`, "OA"},
	{"POST", "/v1/domains?workspace=roles-team", `{"hostname":"not a name"}`, "OA"},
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
	application, err := New(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.db.Close() })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := application.db.SQL().ExecContext(ctx, query, args...); err != nil {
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

	var report []string
	for n, c := range roleRequests {
		line := fmt.Sprintf("%-6s %s", c.method, c.path)
		for _, role := range roles {
			operation := fmt.Sprintf("roles-%d-%s", n, strings.ToLower(role.letter))
			body := strings.ReplaceAll(c.body, "%s", operation)
			if strings.Contains(body, `"expected_generation":0`) {
				var generation int64
				if err := application.db.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.teams WHERE team_id='roles-team'`).Scan(&generation); err != nil {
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
			application.server.Handler.ServeHTTP(recorder, request)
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
			refused := recorder.Code == http.StatusForbidden || recorder.Code == http.StatusNotFound
			if recorder.Code == http.StatusUnauthorized || refused == strings.Contains(c.allowed, role.letter) {
				t.Errorf("%s %s as %s: %d %s, allowed roles are %s", c.method, c.path, role.account, recorder.Code, answer.Error.Code, c.allowed)
			}
		}
		report = append(report, line)
	}
	t.Logf("status by role\n%s", strings.Join(report, "\n"))
}
