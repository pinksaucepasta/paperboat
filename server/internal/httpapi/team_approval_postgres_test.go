package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// approvalTeam makes f.user a plain member of the first team, which requires its company sign-in, and returns the team, its
// owner and a function that sets how long ago the member signed in ("" for never).
func approvalTeam(t *testing.T, f tokenWorkspaceFixture) (team workspace.Scope, boss string, signedIn func(string)) {
	t.Helper()
	team, boss = workspace.Scope{ID: f.teams[0], TeamID: f.teams[0]}, "boss_"+f.user
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, boss)
	f.exec(t, `UPDATE teams SET owner_account=$2,sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team.TeamID, boss)
	f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team.TeamID, boss)
	f.exec(t, `INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',5,now()-interval '1 hour',now()+interval '1 hour')`, team.TeamID)
	return team, boss, func(ago string) {
		t.Helper()
		f.exec(t, `UPDATE team_members SET sso_verified_at=now()-nullif($3,'')::interval WHERE team_id=$1 AND account_id=$2`, team.TeamID, f.user, ago)
	}
}

// An API token made after the company sign-in, and a pb session made from it, keep working when the sign-in runs out. The
// person's own requests do not, and the token gives nobody anything more.
func TestAnAPITokenKeepsItsApprovalPostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	team, boss, signedIn := approvalTeam(t, f)
	path := "/v1/teams/" + team.ID
	if _, _, err := f.tokens.Create(t.Context(), f.user, team, apitokens.CreateInput{Name: "early"}, ""); !errors.Is(err, teams.ErrSSORequired) {
		t.Fatalf("a token without a company sign-in: %v", err)
	}
	signedIn("1 minute")
	token, secret, err := f.tokens.Create(t.Context(), f.user, team, apitokens.CreateInput{Name: "ci"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if token.NeedsApproval {
		t.Error("a token made after the sign-in needs approval")
	}
	bearers := map[string]string{"token": secret, "pb session": f.session(t, secret)}
	person := func(ctx context.Context) error {
		return f.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return workspace.ValidateTx(ctx, tx, f.user, team) })
	}
	works := func(when string, want bool) {
		t.Helper()
		for name, bearer := range bearers {
			if status, _, body := f.do(t, http.MethodGet, path, bearer, ""); (status == http.StatusOK) != want {
				t.Errorf("%s, %s: %d %s", when, name, status, body)
			}
		}
	}
	// The pb session that was refused has ended; pb makes the next one with the same token, still without the person.
	again := func(when string) {
		t.Helper()
		bearers["pb session"] = f.session(t, secret)
		works(when, true)
	}
	works("signed in", true)
	signedIn("2 hours")
	works("ran out", true)
	if err := person(t.Context()); !errors.Is(err, teams.ErrSSORequired) {
		t.Errorf("the person without the token: %v", err)
	}
	if err := person(db.WithCredential(t.Context(), boss, token.ID)); !errors.Is(err, teams.ErrSSORequired) {
		t.Errorf("the person with somebody else's token: %v", err)
	}
	if err := person(db.WithCredential(t.Context(), f.user, "tok_unknown")); !errors.Is(err, teams.ErrSSORequired) {
		t.Errorf("the person with an unknown token: %v", err)
	}

	// It makes and approves nothing.
	for name, bearer := range bearers {
		tokens := "/v1/workspaces/" + team.ID + "/api-tokens"
		for _, route := range [][2]string{{tokens, `{"name":"second"}`}, {tokens + "/" + token.ID + "/approve", `{}`}, {"/v1/auth/teams/" + team.ID + "/start", `{"account":"this"}`}} {
			if status, _, body := f.do(t, http.MethodPost, route[0], bearer, route[1]); status < 400 {
				t.Errorf("%s: POST %s = %d %s", name, route[0], status, body)
			}
		}
	}
	var made int
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM api_tokens WHERE account_id=$1`, f.user).Scan(&made); err != nil || made != 1 {
		t.Errorf("%d tokens, %v", made, err)
	}

	// What stops the person stops the token at once.
	f.exec(t, `UPDATE users SET status='disabled' WHERE id=$1`, f.user)
	works("banned", false)
	f.exec(t, `UPDATE users SET status='active' WHERE id=$1`, f.user)
	again("let in again")
	f.exec(t, `UPDATE api_tokens SET expires_at=now() WHERE id=$1`, token.ID)
	works("expired", false)
	f.exec(t, `UPDATE api_tokens SET expires_at=now()+interval '1 day' WHERE id=$1`, token.ID)
	again("not expired")
	f.exec(t, `UPDATE team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team.ID, f.user)
	works("not a member", false)
	f.exec(t, `UPDATE team_members SET active=true WHERE team_id=$1 AND account_id=$2`, team.ID, f.user)
	again("a member again")
	// The team's owner sees and deletes it.
	page, err := f.tokens.List(t.Context(), boss, team, "active", 50, "")
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != token.ID {
		t.Fatalf("the owner's list: %+v %v", page, err)
	}
	if _, err = f.tokens.Revoke(t.Context(), boss, team, token.ID); err != nil {
		t.Fatal(err)
	}
	works("deleted by the owner", false)
}

// A token from before the team required the sign-in waits for its person, and says so. Nobody else approves it.
func TestAnOlderAPITokenWaitsForItsPersonPostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	team, boss, signedIn := approvalTeam(t, f)
	f.exec(t, `UPDATE teams SET sso_required=false WHERE team_id=$1`, team.ID)
	token, secret, err := f.tokens.Create(t.Context(), f.user, team, apitokens.CreateInput{Name: "old"}, "")
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/teams/" + team.ID
	if status, _, body := f.do(t, http.MethodGet, path, secret, ""); status != http.StatusOK {
		t.Fatalf("before it is required: %d %s", status, body)
	}
	f.exec(t, `UPDATE teams SET sso_required=true WHERE team_id=$1`, team.ID)
	waits := func(when string) {
		t.Helper()
		status, code, body := f.do(t, http.MethodGet, path, secret, "")
		if status != http.StatusForbidden || code != "team_approval_required" || !strings.Contains(body, `"team_id":"`+team.ID+`"`) {
			t.Errorf("%s: %d %s", when, status, body)
		}
	}
	waits("required now")
	signedIn("1 minute")
	waits("the person signed in but did not approve it")
	signedIn("2 hours")
	if _, err = f.tokens.Approve(t.Context(), f.user, team, token.ID); !errors.Is(err, teams.ErrSSORequired) {
		t.Errorf("approved without a sign-in: %v", err)
	}
	if _, err = f.tokens.Approve(t.Context(), boss, team, token.ID); !errors.Is(err, apitokens.ErrNotFound) {
		t.Errorf("approved by the owner: %v", err)
	}
	signedIn("1 minute")
	if approved, err := f.tokens.Approve(t.Context(), f.user, team, token.ID); err != nil || approved.NeedsApproval {
		t.Fatalf("approve: %+v %v", approved, err)
	}
	signedIn("2 hours")
	if status, _, body := f.do(t, http.MethodGet, path, secret, ""); status != http.StatusOK {
		t.Errorf("approved: %d %s", status, body)
	}
}

// A machine asks again and again whether an open connection may stay. One opened with an approved token is judged by the
// token, one the person opened by their sign-in, whoever asks.
func TestAnOpenConnectionIsJudgedByItsLoginPostgres(t *testing.T) {
	f := newTokenWorkspaceFixture(t)
	team, boss, signedIn := approvalTeam(t, f)
	signedIn("1 minute")
	token, _, err := f.tokens.Create(t.Context(), f.user, team, apitokens.CreateInput{Name: "ci"}, "")
	if err != nil {
		t.Fatal(err)
	}
	machine := "mch_" + uuid.NewString()
	f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machine, boss)
	f.exec(t, `INSERT INTO user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,$1,'build','linux','amd64','/w','online','occupied',true,1)`, machine, boss, team.ID)
	f.exec(t, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, team.ID, machine, boss)
	f.exec(t, `INSERT INTO workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:x') ON CONFLICT DO NOTHING`, team.ID)
	f.exec(t, `INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,99,false,'role','member','machine',$2,'terminal',int4range(1,65536) FROM workspace_policies WHERE team_id=$1`, team.ID, machine)
	logins := map[string]string{"token": "cli_token_" + f.user, "person": "cli_person_" + f.user}
	for name, login := range logins {
		f.exec(t, `INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,api_token_id) VALUES($1,$2,'pb','x','cli','linux',ARRAY['machines:connect'],'active',now(),now(),nullif($3,''))`,
			login, f.user, map[string]string{"token": token.ID}[name])
		f.exec(t, `INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,team_id,capabilities,operation_id)
 VALUES('control_plane_signed','open_'||$1::text,$2,$3,$2,$1,'https://invalid.test','term_'||$1::text,now()+interval '1 hour',$4,ARRAY['terminal'],'op_'||$1::text)`, login, machine, f.user, team.ID)
	}
	stand := func(when string, want map[string]bool) {
		t.Helper()
		for name, login := range logins {
			for asker, ctx := range map[string]context.Context{"the machine": t.Context(), "the token": db.WithCredential(t.Context(), f.user, token.ID)} {
				var allowed bool
				if err := f.store.Pool().QueryRow(ctx, `SELECT paperboat.login_team_machine_capability_allowed($1,$2,$3,$4,'terminal')`, login, f.user, team.ID, machine).Scan(&allowed); err != nil || allowed != want[name] {
					t.Errorf("%s, opened by the %s, %s asks: %v %v", when, name, asker, allowed, err)
				}
			}
		}
	}
	stand("signed in", map[string]bool{"token": true, "person": true})
	signedIn("2 hours")
	stand("ran out", map[string]bool{"token": true, "person": false})
	// A change of the team's policy looks at all its open connections.
	f.exec(t, `UPDATE workspace_policies SET version=version+1 WHERE team_id=$1`, team.ID)
	var state string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT state FROM user_machine_access_sessions WHERE id='open_'||$1::text`, logins["token"]).Scan(&state); err != nil || state != "active" {
		t.Errorf("the token's connection is %q after a change of the policy: %v", state, err)
	}
	f.exec(t, `UPDATE api_tokens SET sso_approved_at=NULL WHERE id=$1`, token.ID)
	stand("not approved", map[string]bool{"token": false, "person": false})
}

// The same for a connected AI agent: approved by connecting it right after a company sign-in or by its person later, seen and
// removed by the team's owner, and never able to approve itself.
func TestAnAgentKeepsItsApprovalPostgres(t *testing.T) {
	f := newMCPFixture(t, nil)
	team, boss := "mcp-team-"+f.suffix, "mcp_boss_"+f.suffix
	f.exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, boss)
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, boss)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active,sso_verified_at) VALUES($1,$2,1,'admin',true,NULL),($1,$3,1,'member',true,now())`, team, boss, f.user)
	f.exec(`INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',5,now()-interval '1 hour',now()+interval '1 hour')`, team)
	signedIn := func(ago string) {
		f.exec(`UPDATE team_members SET sso_verified_at=now()-$3::interval WHERE team_id=$1 AND account_id=$2`, team, f.user, ago)
	}
	connect := func() (string, func() (bool, string)) {
		claims := f.issuer.Claims(f.subject, f.resource)
		claims["sid"] = "consent_" + uuid.NewString()
		session := f.connect(f.issuer.Token(t, claims), "Test Agent")
		return fmt.Sprint(claims["sid"]), func() (bool, string) { return f.call(session, "machine_list", map[string]any{"workspace": team}) }
	}
	works := func(when string, list func() (bool, string), want bool) {
		t.Helper()
		if failed, text := list(); failed == want {
			t.Errorf("%s: %s", when, text)
		}
	}
	agents := "/v1/teams/" + team + "/agents"

	first, list := connect()
	works("connected after the sign-in", list, true)
	signedIn("2 hours")
	works("ran out", list, true)
	if status, out := f.api(http.MethodGet, agents, "", true, ""); status != http.StatusForbidden || fmt.Sprint(out["error"].(map[string]any)["code"]) != "team_sso_required" {
		t.Errorf("the person's own request after it ran out: %d %v", status, out)
	}

	second, listSecond := connect()
	works("connected without a sign-in", listSecond, false)
	if _, text := listSecond(); !strings.Contains(text, "approve") {
		t.Errorf("the refusal does not say what to do: %s", text)
	}
	if status, _ := f.api(http.MethodPost, agents+"/"+second+"/approve", `{}`, true, ""); status != http.StatusForbidden {
		t.Errorf("approved without a sign-in: %d", status)
	}
	signedIn("1 minute")
	if status, out := f.api(http.MethodPost, agents+"/"+second+"/approve", `{}`, true, ""); status != http.StatusOK {
		t.Fatalf("approve: %d %v", status, out)
	}
	signedIn("2 hours")
	works("approved", listSecond, true)

	// The owner sees both and removes one; the other stays.
	items, total, err := f.authorizer.TeamAgents(t.Context(), boss, team, 50, 0)
	if err != nil || total != 2 || len(items) != 2 || items[0].Mine || items[0].NeedsApproval {
		t.Fatalf("the owner's list: %+v %d %v", items, total, err)
	}
	if err := f.authorizer.RemoveFromTeam(t.Context(), boss, team, first); err != nil {
		t.Fatal(err)
	}
	works("removed", list, false)
	works("the other agent", listSecond, true)
	f.exec(`UPDATE teams SET sso_required=false WHERE team_id=$1`, team)
	works("removed, and no sign-in is required", list, false)
	f.exec(`UPDATE teams SET sso_required=true WHERE team_id=$1`, team)
	f.exec(`UPDATE team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, f.user)
	works("its person left", listSecond, false)
}

// A company with SAML signs in at the hosted page as anybody of its domains, so it could connect an agent to somebody else's
// account. Such an agent gets nothing before the person approves it in their own console session.
func TestAnAgentOfASAMLDomainWaitsForItsPersonPostgres(t *testing.T) {
	f := newMCPFixture(t, nil)
	team, domain := "mcp-saml-"+f.suffix, "saml-"+f.suffix+".example.test"
	f.exec(`UPDATE users SET primary_email='person@'||$2::text, canonical_email='person@'||$2::text WHERE id=$1`, f.user, domain)
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, f.user)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active,sso_verified_at) VALUES($1,$2,1,'admin',true,now())`, team, f.user)
	call := func(token string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, mcpPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		f.server.Config.Handler.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	agent := func() (string, string) {
		claims := f.issuer.Claims(f.subject, f.resource)
		claims["sid"] = "consent_" + uuid.NewString()
		return fmt.Sprint(claims["sid"]), f.issuer.Token(t, claims)
	}
	waits := func(when, token string) {
		t.Helper()
		status, out := call(token)
		refusal, _ := out["error"].(map[string]any)
		details, _ := refusal["details"].(map[string]any)
		if status != http.StatusForbidden || refusal["code"] != "agent_approval_required" || details["console_url"] != "https://console.example.test/access?tab=agents" {
			t.Errorf("%s: %d %v", when, status, out)
		}
	}
	works := func(when, token string) {
		t.Helper()
		if status, out := call(token); status != http.StatusOK {
			t.Errorf("%s: %d %v", when, status, out)
		}
	}
	approvedForTeam := func(id string) (ok bool) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM team_agents WHERE team_id=$1 AND consent_id=$2 AND approved_at IS NOT NULL)`, team, id).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}

	older, olderToken := agent()
	works("no SAML", olderToken)
	// Another team holds the domain by DNS: it counts all the same.
	f.exec(`INSERT INTO team_sso_domains(domain,team_id,source) VALUES($1,'other-'||$2,'dns')`, domain, team)
	f.exec(`INSERT INTO team_identity_state(team_id,domains,connections) VALUES($1,jsonb_build_array(jsonb_build_object('domain',$2::text,'state','verified')),'[{"id":"conn_1","state":"inactive"}]')`, team, domain)
	works("a connection that was never active", olderToken)
	f.exec(`UPDATE team_identity_state SET connections='[{"id":"conn_1","state":"active"}]' WHERE team_id=$1`, team)
	waits("connected before SAML", olderToken)
	id, token := agent()
	waits("connected with SAML", token)
	if approvedForTeam(id) {
		t.Error("an agent that waits is approved for the team")
	}
	f.exec(`UPDATE team_identity_state SET connections='[]' WHERE team_id=$1`, team)
	waits("SAML switched off again", token)
	f.exec(`UPDATE users SET primary_email='person@other-'||$2::text, canonical_email='person@other-'||$2::text WHERE id=$1`, f.user, domain)
	waits("the person has another address now", token)
	if _, out := f.api(http.MethodGet, "/v1/mcp-clients", "", true, ""); !strings.Contains(fmt.Sprint(out), "needs_approval:true") {
		t.Errorf("the list does not show who waits: %v", out)
	}

	approve := "/v1/mcp-clients/" + id + "/approve"
	for who, bearer := range map[string]string{"pb": f.cliToken, "the agent": token} {
		if status, _ := f.api(http.MethodPost, approve, `{}`, false, bearer); status < 400 {
			t.Errorf("%s approved the agent: %d", who, status)
		}
	}
	f.exec(`UPDATE users SET made_by_company='conn_1' WHERE id=$1`, f.user)
	if status, out := f.api(http.MethodPost, approve, `{}`, true, ""); status != http.StatusForbidden || out["error"].(map[string]any)["code"] != "confirm_email_first" {
		t.Errorf("the company approved its own agent: %d %v", status, out)
	}
	f.exec(`UPDATE users SET made_by_company=NULL WHERE id=$1`, f.user)
	waits("nobody approved it", token)

	status, out := f.api(http.MethodPost, approve, `{}`, true, "")
	if status != http.StatusOK || out["data"].(map[string]any)["client"].(map[string]any)["needs_approval"] != false {
		t.Fatalf("approve: %d %v", status, out)
	}
	works("approved", token)
	if !approvedForTeam(id) || len(f.events("agent.confirmed")) != 1 {
		t.Error("the approval did not reach the team or the log")
	}
	waits("the other agent", olderToken)
	if status, _ := f.api(http.MethodPost, "/v1/mcp-clients/"+older+"/approve", `{}`, true, ""); status != http.StatusOK {
		t.Errorf("approve the older one: %d", status)
	}
	works("the older one approved", olderToken)
}

// team_sso_required names the team that asks, only to its member.
func TestTheRefusalNamesTheTeamToItsMembersPostgres(t *testing.T) {
	f := newMCPFixture(t, nil)
	team, boss := "ask-team-"+f.suffix, "ask_boss_"+f.suffix
	f.exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, boss)
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, boss)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, boss, f.user)
	status, out := f.api(http.MethodGet, "/v1/machines?workspace="+team, "", true, "")
	refusal, _ := out["error"].(map[string]any)
	details, _ := refusal["details"].(map[string]any)
	if status != http.StatusForbidden || refusal["code"] != "team_sso_required" || details["team_id"] != team {
		t.Errorf("a member: %d %v", status, out)
	}
	f.exec(`UPDATE team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, f.user)
	status, out = f.api(http.MethodGet, "/v1/machines?workspace="+team, "", true, "")
	if refusal, _ = out["error"].(map[string]any); status < 400 || refusal["code"] == "team_sso_required" || refusal["details"] != nil {
		t.Errorf("somebody else: %d %v", status, out)
	}
}
