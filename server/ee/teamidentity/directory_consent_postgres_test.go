package teamidentity

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A directory names anyone it likes. The sync adds only people in a domain the team verified; anyone else gets an
// invitation that a sign-in does not accept for them, and everyone can leave or decline and is then left alone.
func TestDirectoryAddsOnlyVerifiedDomainsAndPeopleCanLeavePostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	domain, elsewhere, team := "consent"+x+".test", "elsewhere"+x+".test", "consent-"+x
	owner, carol, erin, frank := "con_owner_"+x, "con_carol_"+x, "con_erin_"+x, "con_frank_"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,'owner@'||$5,'active',true),($2,$2,'carol@'||$5,'active',true),($3,$3,'erin@'||$6,'active',true),($4,$4,'frank@'||$6,'active',true)`, owner, carol, erin, frank, domain, elsewhere)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name,workos_organization_id) VALUES($1,$2,1,'Consent team','org_'||$1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,addon,period_start,period_end) VALUES('team:'||$1,$1,'active',9,'sso_scim',now()-interval '1 day',now()+interval '30 days')`, team)
	everyone := []DirectoryUser{{ID: "du_carol", Email: "carol@" + domain, Active: true}, {ID: "du_erin", Email: "erin@" + elsewhere, Active: true}, {ID: "du_frank", Email: "frank@" + elsewhere, Active: true}}
	fake := &fakeWorkOS{state: OrganizationState{Domains: []Domain{{Domain: domain, State: "verified"}, {Domain: elsewhere, State: "pending"}}, Directory: &Directory{ID: "directory_1", State: "linked"}, Users: everyone}}
	seats := &fakeSeats{}
	s := New(store, fake, config.Default().Business, config.Default().Mail.InvitationLifetimeSeconds, "https://console.example.test/team", seats)
	people := teams.NewService(store)
	sync := func() {
		t.Helper()
		if err := s.Reconcile(ctx, team); err != nil {
			t.Fatal(err)
		}
	}
	member := func(account string) (active bool) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active)`, team, account).Scan(&active); err != nil {
			t.Fatal(err)
		}
		return active
	}
	invitation := func(directoryUser string) (id string) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(max(invitation_id),'') FROM paperboat.team_invitations WHERE team_id=$1 AND directory_user_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, team, directoryUser).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	sync()
	if !member(carol) || member(erin) || member(frank) {
		t.Fatalf("members after the sync: verified domain %v, others %v %v; want only the first", member(carol), member(erin), member(frank))
	}
	for account, email := range map[string]string{erin: "erin@" + elsewhere, frank: "frank@" + elsewhere} {
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			return teams.AcceptDirectoryInvitationsTx(ctx, tx, account, email)
		}); err != nil || member(account) {
			t.Fatalf("signing in accepted the invitation: member=%v err=%v", member(account), err)
		}
	}
	if _, err := people.Accept(ctx, erin, invitation("du_erin"), teams.AcceptRequest{OperationID: "op_accept_" + x}); err != nil {
		t.Fatal(err)
	}
	if _, err := people.DeclineInvitation(ctx, frank, invitation("du_frank"), teams.AcceptRequest{OperationID: "op_decline_" + x}); err != nil {
		t.Fatal(err)
	}
	bought := len(seats.calls)
	sync()
	if !member(erin) || member(frank) || invitation("du_frank") != "" {
		t.Fatalf("after accepting and declining: accepted %v, declined %v, asked again %q", member(erin), member(frank), invitation("du_frank"))
	}

	// Members the directory manages leave by themselves, and the sync neither adds nor invites them nor buys their seat.
	for _, account := range []string{carol, erin} {
		current, err := people.Get(ctx, account, team)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = people.Mutate(ctx, account, team, teams.MutationRequest{OperationID: "op_leave_" + account, ExpectedGeneration: current.Generation, Action: "leave"}); err != nil {
			t.Fatalf("leaving a team the directory manages: %v", err)
		}
	}
	sync()
	if member(carol) || member(erin) || invitation("du_carol") != "" || invitation("du_erin") != "" || len(seats.calls) != bought {
		t.Fatalf("the sync took back people who left: %v %v, invitations %q %q, seats %v", member(carol), member(erin), invitation("du_carol"), invitation("du_erin"), seats.calls)
	}
	// Out of the directory and listed again (a rehire) starts afresh.
	fake.state.Users = nil
	sync()
	fake.state.Users = everyone[:1]
	sync()
	if !member(carol) {
		t.Fatal("a person the directory listed anew was not added")
	}

	// People leave one by one: somebody whose removal has to wait does not keep the others in the team.
	gail := "con_gail_" + x
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,'gail@'||$2,'active',true)`, gail, domain)
	fake.state.Users = []DirectoryUser{everyone[0], {ID: "du_gail", Email: "gail@" + domain, Active: true}}
	sync()
	busy, err := store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Rollback() }()
	if _, err = busy.ExecContext(ctx, `SELECT 1 FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active FOR UPDATE`, team, gail); err != nil {
		t.Fatal(err)
	}
	fake.state.Users = nil
	done := make(chan error, 1)
	go func() { done <- s.Reconcile(ctx, team) }()
	for deadline := time.Now().Add(10 * time.Second); member(carol); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("one removal that waits keeps everybody in the team")
		}
	}
	if !member(gail) {
		t.Fatal("the person whose membership is locked is already gone")
	}
	_ = busy.Rollback()
	if err = <-done; err != nil || member(gail) {
		t.Fatalf("after the wait: member %v, err %v", member(gail), err)
	}
	due := func() (dirty bool) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT dirty FROM paperboat.team_identity_state WHERE team_id=$1`, team).Scan(&dirty); err != nil {
			t.Fatal(err)
		}
		return dirty
	}
	if !due() {
		t.Fatal("no sync checks that everybody who left is gone")
	}
	if sync(); due() {
		t.Fatal("the team stays due with nobody left to remove")
	}
}
