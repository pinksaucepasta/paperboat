package teamidentity

import (
	"context"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

// A directory says who is in the team. It never opens, confirms, renames or takes over an account: whatever it names, by
// creating, changing or activating somebody again, an account it did not make stays as it is and joins only with its person.
func TestPostgresADirectoryNeverTouchesAnAccount(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "accounts")
	ctx := context.Background()
	victim, unproven, ann := "scim_victim_"+f.x, "scim_unproven_"+f.x, "scim_ann_"+f.x
	f.person(victim, "victim@"+f.domain)
	f.person(unproven, "unproven@"+f.domain)
	f.exec(`UPDATE paperboat.users SET email_verified=false WHERE id=$1`, unproven)
	f.connected(ann, "ann@"+f.domain)
	accounts := func() (all string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT string_agg(to_jsonb(u)::text,E'\n' ORDER BY id) FROM paperboat.users u WHERE id LIKE '%'||$1 OR split_part(primary_email,'@',2)=$2`, f.x, f.domain).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := accounts()
	step := func(what string, people map[string]string) {
		t.Helper()
		f.sync()
		if now := accounts(); now != before {
			t.Fatalf("%s changed an account:\n%s\nwas\n%s", what, now, before)
		}
		if n := f.count(`SELECT count(*) FROM paperboat.sessions WHERE user_id=ANY($1)`, []string{victim, unproven, ann}); n != 0 {
			t.Fatalf("%s opened %d sessions", what, n)
		}
		for account, role := range people {
			if got := f.role(account); got != role {
				t.Fatalf("%s: %s is %q, want %q", what, account, got, role)
			}
		}
	}

	// Created with the address of an account that never signed in at the company: an invitation, no membership.
	victimID, unprovenID, annID := f.user("victim@"+f.domain), f.user("unproven@"+f.domain), f.user("ann@"+f.domain)
	nobody := f.user("nobody@" + f.domain)
	step("create", map[string]string{victim: "", unproven: "", ann: "member"})
	if f.invitation(victimID) == "" || f.invitation(unprovenID) == "" || f.invitation(annID) != "" {
		t.Fatal("create: an account that is not connected gets an invitation")
	}

	// Renamed to somebody's address, by PATCH and by PUT: the invitation moves, the account does not, and a member stays the same person.
	f.want(204, "DELETE", "/Users/"+victimID, "")
	f.want(200, "PATCH", "/Users/"+nobody, patch(`{"op":"replace","value":{"userName":"victim@`+f.domain+`","emails":[{"value":"victim@`+f.domain+`","type":"work","primary":true}]}}`))
	step("PATCH of userName and emails", map[string]string{victim: "", ann: "member"})
	if n := f.count(`SELECT count(*) FROM paperboat.team_invitations WHERE team_id=$1 AND directory_user_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL AND recipient_email=$3`, f.team, nobody, "victim@"+f.domain); n != 1 || f.count(`SELECT count(*) FROM paperboat.team_invitations WHERE team_id=$1 AND recipient_email=$2 AND cancelled_at IS NULL`, f.team, "nobody@"+f.domain) != 0 {
		t.Fatal("the invitation of the old address stayed open")
	}
	f.want(204, "DELETE", "/Users/"+nobody, "")
	f.want(200, "PUT", "/Users/"+annID, oktaUser("victim@"+f.domain))
	step("PUT of userName and emails", map[string]string{victim: "", ann: "member"})
	f.want(200, "PUT", "/Users/"+annID, oktaUser("ann@"+f.domain))

	// Activated again: the same member comes back, although leaving ended the connection; somebody else's address does not bring them in.
	f.want(200, "PATCH", "/Users/"+annID, patch(`{"op":"replace","value":{"active":false}}`))
	step("deactivation", map[string]string{ann: ""})
	f.want(200, "PATCH", "/Users/"+annID, patch(`{"op":"replace","value":{"active":true}}`))
	step("re-activation", map[string]string{ann: "member"})
	again := f.user("victim@" + f.domain)
	f.want(200, "PATCH", "/Users/"+again, patch(`{"op":"replace","value":{"active":false}}`))
	f.want(200, "PATCH", "/Users/"+again, patch(`{"op":"replace","value":{"active":true}}`))
	step("re-activation of somebody who never came", map[string]string{victim: ""})

	// Another provider inherits nobody: a connection to the earlier one finds no account.
	old := "scim_old_" + f.x
	f.connected(old, "old@"+f.domain)
	f.exec(`UPDATE paperboat.team_company_identities SET issuer='https://earlier.example.test' WHERE team_id=$1 AND account_id=$2`, f.team, old)
	before = accounts()
	f.user("old@" + f.domain)
	step("a connection to the provider before", map[string]string{old: ""})
}

// The company of another team made the account and says it has this address: that opens no invitation of this team. This
// team's own company does.
func TestPostgresADirectoryInvitationNeedsTheTeamsOwnWord(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "ownword")
	account, email := "scim_made_"+f.x, "made@"+f.domain
	f.person(account, email)
	f.user(email)
	f.sync()
	signIn := func(maker string) string {
		t.Helper()
		f.exec(`UPDATE paperboat.users SET made_by_company=$2,email_verified=false WHERE id=$1`, account, maker)
		if err := f.store.InTx(context.Background(), func(ctx context.Context, tx *db.Tx) error {
			return teams.AcceptDirectoryInvitationsTx(ctx, tx, account, email)
		}); err != nil {
			t.Fatal(err)
		}
		return f.role(account)
	}
	if got := signIn("conn_of_another_team"); got != "" {
		t.Fatalf("another team's company brought %q in", got)
	}
	f.exec(`INSERT INTO paperboat.team_identity_state(team_id,connections) VALUES($1,'[{"id":"conn_own","state":"active"}]') ON CONFLICT(team_id) DO UPDATE SET connections=EXCLUDED.connections`, f.team)
	if got := signIn("conn_own"); got != "member" {
		t.Fatalf("the team's own company: %q", got)
	}
}

// Somebody with an account hears of the invitation without signing in again: by mail once, and in the console's list of
// invitations, which the bell shows with Accept. Somebody without an account gets no mail.
func TestPostgresADirectoryInvitationReachesAnAccount(t *testing.T) {
	f := newSCIMFixture(t, testStore(t), "reaches")
	ctx := context.Background()
	t.Cleanup(mailtest.On(t, f.store))
	account := "scim_here_" + f.x
	f.person(account, "here@"+f.domain)
	id := f.user("here@" + f.domain)
	f.user("nobody@" + f.domain)
	f.sync()
	f.exec(`UPDATE paperboat.team_scim SET revision=revision+1 WHERE team_id=$1`, f.team)
	f.sync()
	mails := func(to string) int {
		return f.count(`SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload->'to'->>0=$1 AND invitation_id IS NOT NULL`, to+"@"+f.domain)
	}
	if here, nobody := mails("here"), mails("nobody"); here != 1 || nobody != 0 {
		t.Fatalf("invitation mails: %d to the account, %d to nobody's address", here, nobody)
	}
	if n := f.count(`SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload->'to'->>0=$1 AND payload->>'text' LIKE '%Your company added you to SCIM team%' AND payload->>'text' NOT LIKE '%admin invited%'`, "here@"+f.domain); n != 1 {
		t.Fatal("the mail does not say that the company added them")
	}
	people := teams.NewService(f.store)
	list, _, err := people.InvitationInventory(ctx, account, "", "", "pending", "", "received", 10, 0)
	if err != nil || len(list) != 1 || list[0].InvitationID != f.invitation(id) || !list[0].FromDirectory {
		t.Fatalf("the account's invitations: %+v %v", list, err)
	}
	if _, err = people.Accept(ctx, account, list[0].InvitationID, teams.AcceptRequest{OperationID: "op_here_" + f.x}); err != nil || f.role(account) != "member" {
		t.Fatalf("accepted: %q %v", f.role(account), err)
	}
}

// The owner and the admins get a mail when somebody sets up, changes or removes the directory.
func TestPostgresAdminsHearOfAChangedDirectory(t *testing.T) {
	f, _ := googleFixture(t)
	ctx := context.Background()
	t.Cleanup(mailtest.On(t, f.store))
	admin, member := "scim_admin_"+f.x, "scim_member_"+f.x
	f.person(admin, "admin@"+f.domain)
	f.person(member, "member@"+f.domain)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, f.team, admin, member)
	mailed := func(what string) {
		t.Helper()
		var to []string
		if err := f.store.Pool().QueryRow(ctx, `SELECT coalesce(array_agg(payload->'to'->>0 ORDER BY payload->'to'->>0),'{}') FROM paperboat.transactional_mail_outbox
 WHERE payload->>'subject'='Paperboat: The directory sync of SCIM team was '||$1 AND payload->>'text' LIKE '%By admin@'||$2||'.%'`, what, f.domain).Scan(&to); err != nil {
			t.Fatal(err)
		}
		if want := []string{"admin@" + f.domain, "owner@" + f.domain}; !slices.Equal(to, want) {
			t.Fatalf("mail that it was %s: %v, want %v", what, to, want)
		}
	}
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	made, err := f.s.CreateSCIMToken(ctx, admin, f.team)
	must(made, err)
	mailed("changed: a new token was made")
	must(f.s.RemoveSCIMToken(ctx, admin, f.team, made.Status.Directory.Tokens[0].ID))
	mailed("changed: a token was removed")
	must(f.s.StopSCIM(ctx, admin, f.team))
	mailed("removed")
	key := googleKeyFile(t)
	must(f.s.SaveGoogle(ctx, admin, f.team, key))
	mailed("set up")
	must(f.s.SaveGoogle(ctx, admin, f.team, key))
	mailed("changed: a new Google key was saved")
}
