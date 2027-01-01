package usermachines

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

func TestPeopleInATerminalAreNamedToEverybodyInItOnPostgres(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	prefix := "participants_" + fmt.Sprint(time.Now().UnixNano()) + "_"
	owner, mate, outsider, team := prefix+"owner", prefix+"mate", prefix+"outsider", prefix+"team"
	machine, session, guest := prefix+"machine", prefix+"session", prefix+"guest"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, command := range []struct{ query, arg string }{
			{`DELETE FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, session},
			{`DELETE FROM paperboat.user_machines WHERE id=$1`, machine},
			{`DELETE FROM paperboat.team_members WHERE team_id=$1`, team},
			{`DELETE FROM paperboat.teams WHERE team_id=$1`, team},
		} {
			_, _ = store.SQL().ExecContext(context.Background(), command.query, command.arg)
		}
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id IN ($1,$2,$3)`, owner, mate, outsider)
	})
	for id, name := range map[string]string{owner: "Ada Owner", mate: "Bo Mate", outsider: "Cy Outsider"} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,display_name,status) VALUES($1,$1,$2,true,$3,'active')`, id, id+"@example.test", name)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, mate)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,'participants','linux','amd64','/workspace','online','occupied')`, machine, owner)
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,name,owner_account) VALUES($1,$2,'shared',$3)`, session, machine, owner)
	exec(`INSERT INTO paperboat.terminal_code_access(terminal_session_id,generation,enabled,code_hash,role,expires_at) VALUES($1,1,true,decode(repeat('ab',32),'hex'),'viewer',now()+interval '1 hour')`, session)
	exec(`INSERT INTO paperboat.terminal_guest_sessions(id,token_hash,terminal_session_id,code_generation,display_name,expires_at) VALUES($1,decode(repeat('cd',32),'hex'),$2,1,'Guesty',now()+interval '1 hour')`, guest, session)
	for i, account := range []string{mate, outsider} { // both opened it in a browser; an unused ticket admits nobody
		browser := prefix + fmt.Sprint(i)
		exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at,workos_session_id,workos_access_expires_at) VALUES($1,$2,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),now()+interval '1 hour','session_'||md5($1),now()+interval '1 hour')`, browser, account)
		exec(`INSERT INTO paperboat.browser_terminal_tickets(token_hash,user_id,browser_session_id,terminal_session_id,origin,role,policy_generation,browser_public_key_sha256,expires_at,consumed_at) VALUES(decode(md5($1)||md5($1),'hex'),$2,$1,$3,'https://app.example.test','viewer',1,repeat('A',43),now()+interval '1 minute',CASE WHEN $4 THEN now() END)`, browser, account, session, account != outsider)
	}
	service := New(store, nil, Policy{}, nil)
	type shown struct{ kind, name, email string }
	people := func(viewer string) map[string]shown {
		t.Helper()
		item, err := service.TerminalSessionSharing(ctx, viewer, session)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]shown{}
		for _, person := range item.People {
			out[person.AccountID] = shown{person.Kind, person.DisplayName, person.Email}
		}
		return out
	}
	// The owner gets the name of everyone who was let in; emails only where the owner may already know them: their own
	// and a team mate's, not an unrelated account's, and a guest has none.
	want := map[string]shown{owner: {"member", "Ada Owner", owner + "@example.test"}, mate: {"member", "Bo Mate", mate + "@example.test"}, guest: {"guest", "Guesty", ""}}
	if got := people(owner); !maps.Equal(got, want) {
		t.Errorf("the owner got %+v, want %+v", got, want)
	}
	exec(`UPDATE paperboat.browser_terminal_tickets SET consumed_at=now() WHERE terminal_session_id=$1`, session)
	if got := people(owner)[outsider]; got != (shown{"member", "Cy Outsider", ""}) {
		t.Errorf("someone outside the team: %+v", got)
	}
	// An address the owner allow-listed for this terminal is known to the owner.
	exec(`UPDATE paperboat.terminal_browser_access_policies SET audience='specific_emails',team_id=NULL,allowed_emails=ARRAY[$2]::text[],interactive_emails=ARRAY[]::text[] WHERE terminal_session_id=$1`, session, outsider+"@example.test")
	if got := people(owner)[outsider]; got.email != outsider+"@example.test" {
		t.Errorf("an allow-listed person's email was hidden from the owner: %+v", got)
	}
	// Everybody else in it is told the names alone: no email, and of others an ID that is no account. A name that is an
	// address, and one nobody gave, are left out.
	noName, address := prefix+"noname", prefix+"address"
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id IN ($1,$2)`, noName, address)
	})
	for id, name := range map[string]string{noName: "", address: "real@example.test"} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,display_name,status) VALUES($1,$1,$2,true,$3,'active')`, id, id+"@example.test", name)
		exec(`INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at,workos_session_id,workos_access_expires_at) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),now()+interval '1 hour','session_'||md5($1),now()+interval '1 hour')`, id)
		exec(`INSERT INTO paperboat.browser_terminal_tickets(token_hash,user_id,browser_session_id,terminal_session_id,origin,role,policy_generation,browser_public_key_sha256,expires_at,consumed_at) VALUES(decode(md5($1)||md5($1),'hex'),$1,$1,$2,'https://app.example.test','viewer',1,repeat('A',43),now()+interval '1 minute',now())`, id, session)
	}
	id := func(account string) string { return terminaldetails.PersonID(session, account) }
	others := map[string]shown{id(owner): {"member", "Ada Owner", ""}, id(mate): {"member", "Bo Mate", ""}, id(guest): {"guest", "Guesty", ""}, id(noName): {"member", "", ""}, id(address): {"member", "", ""}}
	seen := maps.Clone(others)
	seen[outsider] = shown{"member", "Cy Outsider", ""}
	if got := people(outsider); !maps.Equal(got, seen) {
		t.Errorf("a viewer was told %+v, want %+v", got, seen)
	}
	for viewer, ask := range map[string]func() (SharedTerminalSession, error){
		outsider: func() (SharedTerminalSession, error) { return service.TerminalSessionSharing(ctx, outsider, session) },
		guest:    func() (SharedTerminalSession, error) { return service.TerminalBrowserSession(ctx, "", guest, session) },
	} {
		item, err := ask()
		if err != nil {
			t.Fatal(err)
		}
		text, err := json.Marshal(item)
		if err != nil || len(item.People) != 6 || !slices.ContainsFunc(item.People, func(p SessionPerson) bool { return p.AccountID == viewer && p.DisplayName != "" }) {
			t.Errorf("%s was told %s: %v", viewer, text, err)
		}
		for _, account := range []string{owner, mate, outsider, guest, noName, address, "@example.test"} {
			if account != viewer && strings.Contains(string(text), account) {
				t.Errorf("%s was told %s: %s", viewer, account, text)
			}
		}
	}
}

func TestOwnerRemovesAGuestWhoJoinedWithTheCodeOnPostgres(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	prefix := "guestrm_" + fmt.Sprint(time.Now().UnixNano()) + "_"
	owner, other := prefix+"owner", prefix+"other"
	machine, session, guest, kept := prefix+"machine", prefix+"session", prefix+"guest", prefix+"kept"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, session)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id IN ($1,$2)`, owner, other)
	})
	for _, id := range []string{owner, other} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$2,true,'active')`, id, id+"@example.test")
	}
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,'guestrm','linux','amd64','/workspace','online','occupied')`, machine, owner)
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,name,owner_account) VALUES($1,$2,'shared',$3)`, session, machine, owner)
	exec(`INSERT INTO paperboat.terminal_code_access(terminal_session_id,generation,enabled,code_hash,role,expires_at) VALUES($1,1,true,decode(repeat('ab',32),'hex'),'viewer',now()+interval '1 hour')`, session)
	for _, id := range []string{guest, kept} {
		exec(`INSERT INTO paperboat.terminal_guest_sessions(id,token_hash,terminal_session_id,code_generation,display_name,expires_at) VALUES($1,decode(md5($1)||md5($1),'hex'),$2,1,'Guesty',now()+interval '1 hour')`, id, session)
	}
	service := New(store, nil, Policy{}, nil)
	count := func() (n int) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.terminal_guest_sessions WHERE terminal_session_id=$1`, session).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	// Only the terminal's owner may remove anyone; the guest stays.
	if _, err := service.RemoveTerminalParticipant(ctx, other, session, guest, "op", 0); err == nil || count() != 2 {
		t.Fatalf("a stranger removed a guest: err=%v guests=%d", err, count())
	}
	if _, err := service.RemoveTerminalParticipant(ctx, owner, session, guest, "op", 0); err != nil {
		t.Fatalf("owner removing a guest: %v", err)
	}
	if count() != 1 {
		t.Fatalf("guest sessions after removal = %d, want only the other guest left", count())
	}
	var left string
	if err := store.SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.terminal_guest_sessions WHERE terminal_session_id=$1`, session).Scan(&left); err != nil || left != kept {
		t.Fatalf("remaining guest = %q %v, want %q", left, err, kept)
	}
}
