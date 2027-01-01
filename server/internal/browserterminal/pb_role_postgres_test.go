package browserterminal

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// Who is invited to type types from pb, by a credential for that alone; the workspace's policy ends an open guest.
func TestPBTypesWhenInvitedToAndThePolicyEndsAGuestPostgres(t *testing.T) {
	f := newHolderFixture(t)
	store := f.gateway.Tickets.(TicketStore).DB
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	person, cli := f.account+"_person", f.account+"_cli"
	exec(`INSERT INTO users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@example.test',true,'active')`, person)
	t.Cleanup(func() { _, _ = store.SQL().Exec(`DELETE FROM users WHERE id=$1`, person) })
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'paperboat','laptop','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, cli, person)
	for role, scope := range map[string]string{"viewer": "terminal:view", "interactive": "terminal:control"} {
		exec(`UPDATE terminal_browser_access_policies SET audience='specific_emails',allowed_emails=ARRAY[$2::text],interactive_emails=CASE WHEN $3 THEN ARRAY[$2::text] ELSE '{}' END WHERE terminal_session_id=$1`, f.session, person+"@example.test", role == "interactive")
		ticket, streamURL, _, err := f.gateway.IssueCLI(t.Context(), person, cli, f.session, f.origin, testBrowserKeyDigest)
		if err != nil || ticket.Role != role {
			t.Fatalf("invited as %s: %+v %v", role, ticket, err)
		}
		admission, err := f.admit(t, f.request(t, streamURL, ticket.Value), "a")
		if err != nil {
			t.Fatal(err)
		}
		claims, err := f.gateway.Signer.VerifyCredential(admission.Credential, f.gateway.Issuer, "browser_terminal_operation", time.Now())
		if err != nil || len(claims.Scopes) != 1 || claims.Scopes[0] != scope || claims.SessionID != f.session {
			t.Fatalf("credential as %s: %+v %v", role, claims, err)
		}
	}

	service := usermachines.New(store, nil, usermachines.Policy{}, nil)
	service.ConfigureInstallationEncryption("test-encryption-key")
	access, err := service.SetTerminalCodeAccess(t.Context(), f.account, f.session, usermachines.TerminalCodeAccessMutation{Enabled: true, Role: usermachines.TerminalBrowserRoleViewer, ExpiresInSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	guest, err := service.JoinTerminalWithCode(t.Context(), f.session, access.Code, "Guest", "")
	if err != nil {
		t.Fatal(err)
	}
	open := Ticket{GuestSessionID: guest.ID, TerminalSessionID: f.session}
	if _, err := f.gateway.resolveTicketRole(t.Context(), open); err != nil {
		t.Fatalf("a guest: %v", err)
	}
	exec(`INSERT INTO workspace_policies(owner_account,version,source,digest) VALUES($1,1,'{}','x')`, f.account)
	exec(`INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports) SELECT id,0,true,'all','','all_machines','','terminal_watch',int4range(1,65536) FROM workspace_policies WHERE owner_account=$1`, f.account)
	t.Cleanup(func() { _, _ = store.SQL().Exec(`DELETE FROM workspace_policies WHERE owner_account=$1`, f.account) })
	if _, err := f.gateway.resolveTicketRole(t.Context(), open); err == nil {
		t.Fatal("the live check keeps a guest the policy refuses")
	}
}
