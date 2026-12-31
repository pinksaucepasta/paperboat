package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// pb joins a terminal shared by email, or with a code, by its person's own sign-in: that one terminal, as in the browser,
// and nothing else of the machine. The machine has no edge connection, so what is allowed says so.
func TestPBJoinsATerminalSharedByEmailOrCodePostgres(t *testing.T) {
	w := newCredentialWorld(t)
	router := w.f.handler.(authTestOriginHandler).next // what adds a browser's Origin
	const allowed = "machine_edge_unavailable"
	id := uuid.NewString()
	owner, machine, mailed, coded, mine := "owner_"+id, "host_"+id, "mailed_"+id, "coded_"+id, "mine_"+id
	w.f.exec(t, `UPDATE users SET email_verified=true WHERE id=$1`, w.f.user)
	w.f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	w.f.exec(t, `INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,'host','linux','amd64','/workspace','online','occupied')`, machine, owner)
	w.f.exec(t, `INSERT INTO user_machine_terminal_sessions(id,user_machine_id,name,owner_account,desired_state,runtime_state) VALUES($1,$3,'mailed',$4,'open','running'),($2,$3,'coded',$4,'open','running'),($5,$6,'mine',$7,'open','running')`, mailed, coded, machine, owner, mine, w.laptop, w.f.user)
	invite := func() {
		w.f.exec(t, `UPDATE terminal_browser_access_policies SET audience='specific_emails',team_id=NULL,allowed_emails=ARRAY[$2::text] WHERE terminal_session_id=$1`, mailed, w.f.user+"@example.test")
	}
	invite()
	service := usermachines.New(w.f.store, audit.NewWriter(w.f.store), usermachines.Policy{}, nil)
	service.ConfigureInstallationEncryption("test-installation-key")
	newCode := func(generation uint64) usermachines.TerminalCodeAccess {
		t.Helper()
		access, err := service.SetTerminalCodeAccess(t.Context(), owner, coded, usermachines.TerminalCodeAccessMutation{ExpectedGeneration: generation, Enabled: true, Reset: generation > 0, Role: usermachines.TerminalBrowserRoleViewer, ExpiresInSeconds: 3600})
		if err != nil || access.Code == "" {
			t.Fatalf("code: %v", err)
		}
		return access
	}
	access := newCode(0)

	ask := func(path, bearer string, body map[string]string, more ...func(*http.Request)) (int, string, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		for _, set := range more {
			set(r)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		if bearer != "" && len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s set a cookie", path)
		}
		var out ErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Error.Code, rec.Body.String()
	}
	want := func(what string, status int, code string) func(int, string, string) {
		return func(gotStatus int, gotCode, body string) {
			t.Helper()
			if gotStatus != status || gotCode != code {
				t.Errorf("%s = %d %s, want %d %q", what, gotStatus, body, status, code)
			}
		}
	}
	terminal := func(id, action string) string { return "/v1/terminal-sessions/" + id + "/" + action }
	key := map[string]string{"browser_public_key_sha256": strings.Repeat("A", 43)}
	join := func(code string) map[string]string { return map[string]string{"code": code} }
	pb := w.origin(byPerson).bearer
	fromConsole := func(r *http.Request) { r.Header.Set("Origin", "https://login.example.test") }
	signedIn := func(r *http.Request) { addCookies(r, w.cookies) }
	csrf := func(r *http.Request) { r.Header.Set(auth.CSRFHeaderName, csrfCookie(t, w.cookies)) }

	want("the invited person", http.StatusConflict, allowed)(ask(terminal(mailed, "browser-ticket"), pb, key))
	// The pb that a person installed on a machine is signed in as them, so it may join too.
	want("their pb on a machine", http.StatusConflict, allowed)(ask(terminal(mailed, "browser-ticket"), w.install(w.pair(w.enroll(pb))).AccessToken, key))
	w.f.exec(t, `UPDATE users SET email_verified=false WHERE id=$1`, w.f.user)
	want("an address nobody confirmed", http.StatusNotFound, "terminal_session_not_found")(ask(terminal(mailed, "browser-ticket"), pb, key))
	w.f.exec(t, `UPDATE users SET email_verified=true WHERE id=$1`, w.f.user)
	want("a terminal not shared with them", http.StatusNotFound, "terminal_session_not_found")(ask(terminal(coded, "browser-ticket"), pb, key))
	want("their own terminal", http.StatusNotFound, "terminal_session_not_found")(ask(terminal(mine, "browser-ticket"), pb, key))
	want("the wrong code", http.StatusNotFound, "terminal_code_unavailable")(ask(terminal(coded, "code-join"), pb, join("WRONG-CODE")))

	// The code: a guest of that terminal, named after the account, whose token opens it alone.
	status, _, body := ask(terminal(coded, "code-join"), pb, join(access.Code))
	var joined struct {
		Data struct {
			AccessMethod string `json:"access_method"`
			GuestToken   string `json:"guest_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &joined); err != nil || status != http.StatusOK || joined.Data.AccessMethod != "code" || joined.Data.GuestToken == "" {
		t.Fatalf("the right code = %d %v", status, err)
	}
	var name string
	if err := w.f.store.SQL().QueryRowContext(t.Context(), `SELECT display_name FROM terminal_guest_sessions WHERE terminal_session_id=$1`, coded).Scan(&name); err != nil || name != "Person" {
		t.Errorf("the guest is called %q, %v", name, err)
	}
	guest := func(token string) map[string]string {
		return map[string]string{"guest_token": token, "browser_public_key_sha256": strings.Repeat("A", 43)}
	}
	want("the guest", http.StatusConflict, allowed)(ask(terminal(coded, "guest-browser-ticket"), pb, guest(joined.Data.GuestToken)))
	want("another token", http.StatusNotFound, "terminal_code_unavailable")(ask(terminal(coded, "guest-browser-ticket"), pb, guest(strings.Repeat("A", 43))))
	want("the token at another terminal", http.StatusNotFound, "terminal_code_unavailable")(ask(terminal(mailed, "guest-browser-ticket"), pb, guest(joined.Data.GuestToken)))
	want("the token as a sign-in", http.StatusUnauthorized, "unauthenticated")(ask(terminal(coded, "browser-ticket"), joined.Data.GuestToken, key))

	routes := map[string]map[string]string{terminal(mailed, "browser-ticket"): key, terminal(coded, "code-join"): join(access.Code), terminal(coded, "guest-browser-ticket"): guest(joined.Data.GuestToken)}
	// Only a person's own sign-in, and never beside what a browser sends.
	for path, body := range routes {
		for _, kind := range []string{byToken, bySession, byPersonalSession, byRecipe} {
			if status, code, _ := ask(path, w.origin(kind).bearer, body); status != http.StatusForbidden && status != http.StatusUnauthorized {
				t.Errorf("%s with a %s = %d %s", path, kind, status, code)
			}
		}
		want(path+" with an origin", http.StatusForbidden, "origin_failed")(ask(path, pb, body, fromConsole))
		want(path+" with cookies", http.StatusForbidden, "origin_failed")(ask(path, pb, body, signedIn, csrf))
		want(path+" with all of a browser", http.StatusForbidden, "origin_failed")(ask(path, pb, body, fromConsole, signedIn, csrf))
		want(path+" with a bad sign-in", http.StatusUnauthorized, "unauthenticated")(ask(path, "nothing", body))
		if status, code, _ := ask(path, "", body); status != http.StatusForbidden && status != http.StatusUnauthorized {
			t.Errorf("%s with nothing = %d %s", path, status, code)
		}
	}
	// The browser's own way is as it was.
	want("the console", http.StatusConflict, allowed)(ask(terminal(mailed, "browser-ticket"), "", key, fromConsole, signedIn, csrf))
	if status, _, _ := ask(terminal(mailed, "browser-ticket"), "", key, fromConsole, signedIn); status != http.StatusForbidden {
		t.Errorf("the console without its CSRF token = %d", status)
	}

	// Nothing else of the machine opens to either of them.
	for _, action := range []string{"connection-descriptor", "exec-descriptor", "ssh-descriptor", "file-transfer-descriptor", "browser-ticket", "terminal-sessions"} {
		if status, code, _ := ask("/v1/machines/"+machine+"/"+action, pb, map[string]string{"source_machine_id": w.laptop, "browser_public_key_sha256": key["browser_public_key_sha256"]}); status < 400 || status >= 500 || code == allowed {
			t.Errorf("%s of the machine = %d %s", action, status, code)
		}
	}
	for _, shared := range []string{mailed, coded} {
		if status, code, _ := ask(terminal(shared, "connection-descriptor"), pb, map[string]string{"source_machine_id": w.laptop}); status < 400 || status >= 500 {
			t.Errorf("a direct connection to %s = %d %s", shared, status, code)
		}
	}

	// Shared with a team whose company sign-in is due.
	team := "sso-" + id
	w.f.exec(t, `INSERT INTO teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, owner)
	w.f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, w.f.user)
	w.f.exec(t, `INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, team)
	w.f.exec(t, `UPDATE terminal_browser_access_policies SET audience='team',team_id=$2,allowed_emails='{}' WHERE terminal_session_id=$1`, mailed, team)
	want("a due company sign-in", http.StatusForbidden, "team_sso_required")(ask(terminal(mailed, "browser-ticket"), pb, key))
	w.f.exec(t, `UPDATE team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, team, w.f.user)
	want("a done company sign-in", http.StatusConflict, allowed)(ask(terminal(mailed, "browser-ticket"), pb, key))

	// Taken away: the person, the terminal, the code.
	w.f.exec(t, `UPDATE terminal_browser_access_policies SET audience='owner',team_id=NULL,allowed_emails='{}' WHERE terminal_session_id=$1`, mailed)
	want("a removed person", http.StatusNotFound, "terminal_session_not_found")(ask(terminal(mailed, "browser-ticket"), pb, key))
	invite()
	w.f.exec(t, `UPDATE user_machine_terminal_sessions SET desired_state='closed',runtime_state='closed' WHERE id=$1`, mailed)
	want("a closed terminal", http.StatusNotFound, "terminal_session_not_found")(ask(terminal(mailed, "browser-ticket"), pb, key))
	newCode(access.Generation)
	want("the guest of an old code", http.StatusNotFound, "terminal_code_unavailable")(ask(terminal(coded, "guest-browser-ticket"), pb, guest(joined.Data.GuestToken)))
	want("the old code", http.StatusNotFound, "terminal_code_unavailable")(ask(terminal(coded, "code-join"), pb, join(access.Code)))
	w.f.exec(t, `UPDATE terminal_code_access SET attempts=$2,attempts_window=now() WHERE terminal_session_id=$1`, coded, usermachines.TerminalCodeAttemptsPerMinute)
	want("too many codes", http.StatusTooManyRequests, "terminal_code_rate_limited")(ask(terminal(coded, "code-join"), pb, join("WRONG-CODE")))
}

// pb finds what is shared by email in the list that names no workspace.
func TestTheInvitedPersonsPBListsTheTerminalPostgres(t *testing.T) {
	w := newCredentialWorld(t)
	router := w.f.handler.(authTestOriginHandler).next
	id := uuid.NewString()
	owner, machine, mailed, other, mine := "owner_"+id, "host_"+id, "mailed_"+id, "other_"+id, "mine_"+id
	w.f.exec(t, `UPDATE users SET email_verified=true WHERE id=$1`, w.f.user)
	w.f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	w.f.exec(t, `INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,'host','linux','amd64','/workspace','online','occupied')`, machine, owner)
	w.f.exec(t, `INSERT INTO user_machine_terminal_sessions(id,user_machine_id,name,owner_account,desired_state,runtime_state) VALUES($1,$3,'mailed',$4,'open','running'),($2,$3,'other',$4,'open','running'),($5,$6,'mine',$7,'open','running')`, mailed, other, machine, owner, mine, w.laptop, w.f.user)
	w.f.exec(t, `UPDATE terminal_browser_access_policies SET audience='specific_emails',team_id=NULL,allowed_emails=ARRAY[$2::text] WHERE terminal_session_id=$1`, mailed, w.f.user+"@example.test")

	list := func(what, query, bearer string, want ...string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/v1/terminal-sessions?"+query, nil)
		r.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		var out struct {
			Data struct {
				Items []struct {
					ID          string `json:"id"`
					Role        string `json:"role"`
					BrowserOnly bool   `json:"browser_only"`
				} `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", what, rec.Code, rec.Body)
		}
		var got []string
		for _, item := range out.Data.Items {
			got = append(got, item.ID)
			if item.ID == mailed && (item.Role != "viewer" || !item.BrowserOnly) {
				t.Errorf("%s: %+v, want a viewer of the terminal alone", what, item)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s lists %v, want %v", what, got, want)
		}
	}
	pb := w.origin(byPerson).bearer
	list("the invited person", "owner=shared", pb, mailed)
	list("their Personal workspace", "owner=shared&workspace=personal", pb)
	list("the list without a filter", "", pb, mine)
	list("a sign-in held to Personal", "owner=shared", w.origin(byPersonalSession).bearer)
	w.f.exec(t, `UPDATE users SET email_verified=false WHERE id=$1`, w.f.user)
	list("an address nobody confirmed", "owner=shared", pb)
	w.f.exec(t, `UPDATE users SET email_verified=true WHERE id=$1`, w.f.user)
	w.f.exec(t, `UPDATE terminal_browser_access_policies SET audience='owner',allowed_emails='{}' WHERE terminal_session_id=$1`, mailed)
	list("a removed person", "owner=shared", pb)
}

// A credential that already has a principal of its own here is an API token or a hosted agent.
func TestAnAgentDoesNotJoinASharedTerminal(t *testing.T) {
	never := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("let in") })
	r := httptest.NewRequest(http.MethodPost, "/v1/terminal-sessions/term/browser-ticket", nil)
	r.Header.Set("Authorization", "Bearer agent")
	w := httptest.NewRecorder()
	fromPB(&auth.DeviceService{}, never, never).ServeHTTP(w, r.WithContext(clientContext(r.Context(), auth.ClientPrincipal{})))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "pb_sign_in_required") {
		t.Fatalf("an agent = %d %s", w.Code, w.Body)
	}
}

func TestAGuestIsNamedAfterTheAccount(t *testing.T) {
	for account, want := range map[string]string{
		"Ana": "Ana", "\u0645\u06cc\u200c\u0631\u0627": "\u0645\u06cc\u0631\u0627", "Jo\u00adhn": "John", "\u200d": "Guest", "": "Guest", "ana@example.test": "Guest",
	} {
		if got := guestName(account); got != want {
			t.Errorf("%q is called %q, want %q", account, got, want)
		}
	}
}
