package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A refused machine or tunnel of a team that waits for the caller's SSO sign-in says so on every route; every other
// refusal, and one the sign-in would not change, stays what it was.
func TestARefusalNamesTheMissingTeamSSO(t *testing.T) {
	due := func(_ context.Context, account string, about usermachines.SSOSubject) (string, error) {
		if account == "usr_1" && (about.Machine == "m_team" || about.Tunnel == "t_team" || about.Service == "s_team" || about.Session == "term_team" || about.Team == "team") {
			return "team", nil
		}
		return "", nil
	}
	for _, c := range []struct {
		path, code string
		status     int
		tunnel     bool
		want       int
		wantCode   string
	}{
		{"/machines/m_team", "machine_not_found", 404, false, 403, "team_sso_required"},
		{"/machines/m_team", "machine_offline", 409, false, 403, "team_sso_required"},
		{"/machines/m_team", "machine_installation_invalid", 409, false, 403, "team_sso_required"},
		{"/tunnels/t_team", "tunnel_not_found", 404, true, 403, "team_sso_required"},
		{"/services/s_team", "service_not_found", 404, false, 403, "team_sso_required"},
		{"/sessions/term_team", "terminal_session_not_found", 404, false, 403, "team_sso_required"},
		{"/machines/m_other", "machine_not_found", 404, false, 404, "machine_not_found"},
		{"/tunnels/t_other", "tunnel_not_found", 404, true, 404, "tunnel_not_found"},
		{"/machines/m_team", "insufficient_scope", 403, false, 403, "insufficient_scope"},
		{"/machines/m_team", "outside_token_workspace", 403, false, 403, "outside_token_workspace"},
		{"/machines/m_team", "conflict", 409, false, 409, "conflict"},
		{"/machines/m_team", "conflict_resolution_stale", 409, false, 409, "conflict_resolution_stale"},
	} {
		mux := http.NewServeMux()
		refuse := func(w http.ResponseWriter, r *http.Request) {
			r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_1"}}))
			if c.tunnel {
				writeTunnelAPIError(w, r, c.status, c.code, "no", "unchanged", false, "none")
				return
			}
			writeError(w, r, c.status, c.code, "no")
		}
		mux.HandleFunc("GET /machines/{machine_id}", refuse)
		mux.HandleFunc("GET /tunnels/{tunnel_id}", refuse)
		mux.HandleFunc("GET /services/{service_id}", refuse)
		mux.HandleFunc("GET /sessions/{session_id}", refuse)
		w := httptest.NewRecorder()
		withSSODue(due, mux).ServeHTTP(w, httptest.NewRequest("GET", c.path, nil))
		if w.Code != c.want || !strings.Contains(w.Body.String(), `"code":"`+c.wantCode+`"`) {
			t.Errorf("%s refused with %d %s = %d %s, want %d %s", c.path, c.status, c.code, w.Code, w.Body, c.want, c.wantCode)
		}
	}
}

// A create names its machine in the body or by the machine's proof, with no person signed in to the request.
func TestARefusedCreateNamesTheMissingTeamSSO(t *testing.T) {
	due := func(_ context.Context, account string, about usermachines.SSOSubject) (string, error) {
		if account == "usr_1" && (about.Machine == "m_team" || about.Team == "team") {
			return "team", nil
		}
		return "", nil
	}
	for _, c := range []struct {
		account, machine, team string
		want                   int
	}{{"usr_1", "m_team", "", 403}, {"usr_1", "m_own", "team", 403}, {"usr_1", "m_own", "", 404}, {"usr_2", "m_team", "team", 404}} {
		w := httptest.NewRecorder()
		withSSODue(due, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.team != "" {
				r = r.WithContext(workspace.WithContext(r.Context(), workspace.Scope{ID: c.team, TeamID: c.team}))
			}
			writeTunnelAPIError(w, withSSONamed(r, c.account, usermachines.SSOSubject{Machine: c.machine}), 404, "tunnel_not_found", "no", "unchanged", false, "none")
		})).ServeHTTP(w, httptest.NewRequest("POST", "/tunnels", nil))
		if w.Code != c.want {
			t.Errorf("%+v = %d %s", c, w.Code, w.Body)
		}
	}
}

// Over HTTP: an admin of a team that waits for their sign-in is told so for the team's machine, an outsider hears nothing.
func TestATeamsMachineAsksForSSOOverHTTPPostgres(t *testing.T) {
	f := newSendPrepareFixture(t)
	account := func(name string) ([]*http.Cookie, string) {
		email := name + "-" + f.suffix + "@invalid.test"
		return loginCookies(t, f.router, name+"_"+f.suffix+":"+email+":"+name), userIDByEmail(t, f.store, email)
	}
	_, boss := account("sso-boss")
	admin, adminID := account("sso-admin")
	outsider, _ := account("sso-outsider")
	const machine, team = "machine_sso_team", "sso-http-team"
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, boss)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'admin',true)`, team, boss, adminID)
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,'env_sso_team','team-box','linux','amd64','/workspace','online','occupied',true,1,$3)`, machine, boss, team)
	do := func(method, path, body string, cookies []*http.Cookie) (int, string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		addCookies(r, cookies)
		r.Header.Set(auth.CSRFHeaderName, csrfCookie(t, cookies))
		r.Header.Set("Idempotency-Key", strings.ReplaceAll(path, "/", "-"))
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for _, route := range []struct{ method, path, body string }{
		{"GET", "", ""},
		{"PATCH", "", `{"alias":"mine"}`},
		{"GET", "/maintenance-approvals", ""},
		{"GET", "/terminal-sessions", ""},
	} {
		if code, body := do(route.method, "/v1/machines/"+machine+route.path, route.body, admin); code != 403 || !strings.Contains(body, `"team_sso_required"`) {
			t.Errorf("%s %s without the sign-in = %d %s", route.method, route.path, code, body)
		}
		if code, body := do(route.method, "/v1/machines/"+machine+route.path, route.body, outsider); code != 404 || strings.Contains(body, "sso") {
			t.Errorf("%s %s by an outsider = %d %s", route.method, route.path, code, body)
		}
	}
	if code, body := do("GET", "/v1/machines", "", admin); code != 200 || strings.Contains(body, machine) {
		t.Errorf("the list without the sign-in = %d %s", code, body)
	}
	f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE account_id=$1`, adminID)
	if code, body := do("GET", "/v1/machines/"+machine, "", admin); code != 200 {
		t.Errorf("signed in = %d %s", code, body)
	}
}
