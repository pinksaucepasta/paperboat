package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A terminal shared with a team opened without the team's SSO sign-in when the request named no workspace. Named or not,
// the member is told to sign in; the terminal's owner and a person it is shared with by email are not asked.
func TestASharedTerminalAsksItsViewerForTheTeamsSSOPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	boss, owner, viewer, team := "sso_boss_"+suffix, "sso_owner_"+suffix, "sso_viewer_"+suffix, "sso-team-"+suffix
	// shared: with the team, natively. linked: with the team, by its browser link. personal: with the viewer's email.
	machine, source, shared, linked, personal := "sso_host_"+suffix, "sso_source_"+suffix, "sso_shared_"+suffix, "sso_linked_"+suffix, "sso_personal_"+suffix
	exec(`INSERT INTO users(id,workos_subject,primary_email,status,email_verified) SELECT x,x,x||'@example.test','active',true FROM unnest($1::text[]) x`, []string{boss, owner, viewer})
	// The host is offline: a connect that is allowed says so instead of signing a credential.
	exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$1,'linux','amd64','/workspace','offline','occupied',false,ARRAY['terminal_host'],ARRAY['terminal_host']),($3,$4,$3,'linux','amd64','/workspace','online','occupied',true,ARRAY['terminal_host'],ARRAY['terminal_host'])`, machine, owner, source, viewer)
	exec(`INSERT INTO teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, boss)
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) SELECT $1,x,1,'member',true FROM unnest($2::text[]) x`, team, []string{boss, owner, viewer})
	exec(`INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, team)
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,name,desired_state,runtime_state,runtime_generation) SELECT x,$2,$3,x,'open','running',1 FROM unnest($1::text[]) x`, []string{shared, linked, personal}, machine, owner)
	exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, team, shared, owner)
	exec(`INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, team, shared)
	exec(`UPDATE terminal_browser_access_policies SET audience='team',team_id=$2 WHERE terminal_session_id=$1`, linked, team)
	exec(`UPDATE terminal_browser_access_policies SET audience='specific_emails',allowed_emails=ARRAY[$2::text] WHERE terminal_session_id=$1`, personal, viewer+"@example.test")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for _, item := range []struct{ query, id string }{
			{`DELETE FROM team_resource_bindings WHERE team_id=$1`, team},
			{`DELETE FROM user_machine_terminal_sessions WHERE user_machine_id=$1`, machine},
			{`DELETE FROM billing_workspaces WHERE team_id=$1`, team},
			{`DELETE FROM teams WHERE team_id=$1`, team},
			{`DELETE FROM user_machines WHERE id=$1`, machine},
			{`DELETE FROM user_machines WHERE id=$1`, source},
		} {
			if _, err := store.SQL().ExecContext(ctx, item.query, item.id); err != nil {
				t.Errorf("%s: %v", item.query, err)
			}
		}
	})

	machines := usermachines.New(store, audit.NewWriter(store), usermachines.Policy{}, nil)
	routes := http.NewServeMux()
	routes.Handle("GET /sharing/{session_id}", terminalSessionSharing(machines))
	routes.Handle("POST /connect/{session_id}", sharedTerminalConnectionDescriptor(machines))
	ask := func(account, method, path string) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(`{"source_machine_id":"`+source+`"}`))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: account}, Client: &auth.ClientPrincipal{SessionID: "sso_cli_" + suffix}}))
		w := httptest.NewRecorder()
		workspaceQueryContext(requireWorkspaceSelection(workspace.New(store), routes)).ServeHTTP(w, r)
		if w.Code == http.StatusOK {
			return "ok"
		}
		if strings.Contains(w.Body.String(), `"team_sso_required"`) && w.Code == http.StatusForbidden {
			return "sso"
		}
		return fmt.Sprint(w.Code, w.Body.String())
	}
	resolve := func(session string) string {
		t.Helper()
		_, err := teams.NewService(store).ResolveTerminalSession(t.Context(), viewer, session)
		return outcome(err)
	}
	browser := func(account, session string) string {
		t.Helper()
		_, err := machines.ResolveTerminalBrowserRole(t.Context(), account, session)
		return outcome(err)
	}
	check := func(when, want string) {
		t.Helper()
		got := map[string]string{
			"resolve": resolve(shared), "browser link": browser(viewer, linked), "details of the browser link": ask(viewer, "GET", "/sharing/"+linked),
		}
		for _, named := range []string{"", "?workspace=" + team} {
			got["details"+named] = ask(viewer, "GET", "/sharing/"+shared+named)
			got["connect"+named] = ask(viewer, "POST", "/connect/"+shared+named)
		}
		for what, answer := range got {
			if answer != want {
				t.Errorf("%s, %s: %s, want %s", when, what, answer, want)
			}
		}
		// The owner is a member whose own SSO sign-in is due all along.
		for what, answer := range map[string]string{
			"owner's details": ask(owner, "GET", "/sharing/"+shared), "owner's browser": browser(owner, shared),
			"shared by email, details": ask(viewer, "GET", "/sharing/"+personal), "shared by email, browser": browser(viewer, personal),
		} {
			if answer != "ok" {
				t.Errorf("%s, %s: %s, want ok", when, what, answer)
			}
		}
	}
	signedIn := func(when string) {
		t.Helper()
		exec(`UPDATE team_members SET sso_verified_at=now()-$3::interval WHERE team_id=$1 AND account_id=$2`, team, viewer, when)
	}
	check("never signed in", "sso")
	signedIn("0")
	check("signed in", "ok")
	signedIn("2 hours")
	check("sign-in ran out", "sso")
	exec(`UPDATE teams SET sso_required=false WHERE team_id=$1`, team)
	check("SSO not required", "ok")

	// What is not shared with an account stays unknown to it, whatever its SSO.
	exec(`UPDATE teams SET sso_required=true WHERE team_id=$1`, team)
	exec(`UPDATE team_terminal_session_grants SET active=false WHERE terminal_session_id=$1`, shared)
	if got := ask(viewer, "GET", "/sharing/"+shared); !strings.HasPrefix(got, "404") {
		t.Errorf("a terminal no longer shared: %s, want 404", got)
	}
}

func outcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, teams.ErrSSORequired):
		return "sso"
	}
	return err.Error()
}

// The console and pb lead to the sign-in by this code: neither the ticket nor a change of the sharing hides it.
func TestASharedTerminalsSSORefusalKeepsItsCode(t *testing.T) {
	for name, write := range map[string]func(http.ResponseWriter, *http.Request){
		"browser ticket": func(w http.ResponseWriter, r *http.Request) {
			writeTerminalBrowserTicket(w, r, nil, browserterminal.Ticket{}, "", browserterminal.Decision{}, teams.ErrSSORequired)
		},
		"sharing": func(w http.ResponseWriter, r *http.Request) {
			writeTerminalSharingMutation(w, r, usermachines.SharedTerminalSession{}, teams.ErrSSORequired)
		},
	} {
		w := httptest.NewRecorder()
		write(w, httptest.NewRequest("POST", "/", nil))
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"team_sso_required"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}
