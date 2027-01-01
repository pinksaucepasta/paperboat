package signin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
)

func everyoneWaits(r *signinrules.Rules) { r.Registrations = signinrules.RegistrationsEveryone }

// waits fails unless the sign-in ended at "waiting", with nothing that opens anything.
func waits(t *testing.T, how string, out Outcome, err error) {
	t.Helper()
	if err != nil || out.State != StateWaiting || out.Session != nil || out.Operator != nil || out.Passkeys != nil || out.JoinedTeam != nil {
		t.Fatalf("%s: %+v %v", how, out, err)
	}
}

// waiting is somebody who signed up with a password on a server without mail.
func (s *Service) waiting(t *testing.T, ctx context.Context) (id, email string) {
	t.Helper()
	email = address("waiting")
	out, _, err := s.SignUp(ctx, email, "New", testPassword)
	waits(t, "sign-up", out, err)
	if err = s.Store.Pool().QueryRow(ctx, `SELECT id FROM paperboat.users WHERE primary_email=$1 AND status='waiting'`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `UPDATE paperboat.users SET status='active' WHERE id=$1 AND status='waiting'`, id)
	})
	return id, email
}

func (s *Service) nothingOpen(t *testing.T, id string) {
	t.Helper()
	if n := s.count(t, `SELECT (SELECT count(*) FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL)+(SELECT count(*) FROM paperboat.pending_sign_ins WHERE user_id=$1)
 +(SELECT count(*) FROM paperboat.cli_client_sessions WHERE user_id=$1)+(SELECT count(*) FROM paperboat.team_members WHERE account_id=$1)`, id); n != 0 {
		t.Fatalf("somebody who waits has %d sessions, sign-ins or teams", n)
	}
}

func TestWhoSignsUpWaitsAtEveryWayIn(t *testing.T) {
	s, ctx := testService(t)
	// Active first, to get a passkey and an authenticator; then as if they had never been let in.
	id, email := s.account(t, ctx)
	key := s.withPasskey(t, ctx, id)
	s.enroll(t, ctx, Person{UserID: id})
	half, err := s.PasswordSignIn(ctx, email, testPassword)
	if err != nil || half.State != stepFactor {
		t.Fatalf("%+v %v", half, err)
	}
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET status='waiting' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `UPDATE paperboat.users SET status='active' WHERE id=$1 AND status='waiting'`, id)
	})
	if _, err = s.VerifyFactor(ctx, half.Session.Token, half.Session.CSRFToken, "000000"); !errors.Is(err, auth.ErrWaiting) {
		t.Fatalf("a sign-in half done: %v", err)
	}
	if _, err = s.Store.Pool().Exec(ctx, `DELETE FROM paperboat.pending_sign_ins WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.sessions SET revoked_at=now() WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}

	out, err := s.PasswordSignIn(ctx, email, testPassword)
	waits(t, "password", out, err)
	if _, err = s.PasswordSignIn(ctx, email, "not the password"); err != ErrWrongCredentials {
		t.Fatalf("a wrong password says nothing about waiting: %v", err)
	}
	out, err = s.passkeySignIn(t, ctx, key)
	waits(t, "passkey", out, err)

	var link string
	if err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		link, _, err = s.resetLinkTx(ctx, tx, id, "forgot")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err = s.UseLink(ctx, LinkUse{Token: token(t, link), Password: testPassword + "!"})
	waits(t, "reset link", out, err)
	s.nothingOpen(t, id)

	// pb and the phone app are approved by a session, and the one writer of their sessions asks for an active account.
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return auth.CreateClientSessionTx(ctx, tx, auth.ByPerson(), dbsqlc.CreateClientSessionParams{UserID: id}, "a", "r", auth.ClientTokenPolicy{})
	})
	var refused *auth.DeviceError
	if !errors.As(err, &refused) || refused.Code != "access_denied" {
		t.Fatalf("pb: %v", err)
	}
}

// The browser page of pb and the phone app is not reached without a session; even an approval in the name of somebody who waits
// gives the device nothing.
func TestADeviceOfWhoWaitsGetsNoSession(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	id, _ := s.waiting(t, ctx)
	cli := config.Default().CLIAuth
	// What pb and the app ask for (cli/internal/api: ClientScopes, AppScopes).
	for device, scopes := range map[string][]string{"desktop": cli.AllowedScopes, "app": {"account:read", "machines:read", "machines:connect", "session:refresh", "tunnels:read", "inbox:share", "diagnostics:upload"}} {
		grant, err := s.Devices.Authorize(ctx, auth.DeviceAuthorizationInput{ClientID: cli.ClientID, ClientLabel: "Waiting", DeviceType: device, OS: "linux", Scopes: scopes, Network: "192.0.2.8", Installation: map[string]string{"app": strings.Repeat("a1", 16)}[device]})
		if err != nil {
			t.Fatal(err)
		}
		if device == "app" {
			// What the sign-in page does once the server said that they wait; a wrong code ends nothing.
			for _, code := range []string{"AAAA-AAAA", grant.UserCode} {
				if err = s.Devices.RefuseWaiting(ctx, code, id); err != nil {
					t.Fatal(err)
				}
			}
			var refused *auth.DeviceError
			if _, err = s.Devices.Poll(ctx, auth.DeviceTokenInput{ClientID: cli.ClientID, DeviceCode: grant.DeviceCode, Network: "192.0.2.8"}); !errors.As(err, &refused) || refused.Code != "approval_pending" {
				t.Fatalf("the app is not told: %v", err)
			}
			continue
		}
		_, _ = s.Devices.Decide(ctx, grant.UserCode, id, true, "")
		if got, err := s.Devices.Poll(ctx, auth.DeviceTokenInput{ClientID: cli.ClientID, DeviceCode: grant.DeviceCode, Network: "192.0.2.8"}); err == nil || got.AccessToken != "" {
			t.Fatalf("%s: a session for somebody who waits: %v", device, err)
		}
	}
	s.nothingOpen(t, id)

	// Somebody who is in ends no request this way.
	in, _ := s.account(t, ctx)
	grant, err := s.Devices.Authorize(ctx, auth.DeviceAuthorizationInput{ClientID: cli.ClientID, ClientLabel: "In", DeviceType: "desktop", OS: "linux", Scopes: cli.AllowedScopes, Network: "192.0.2.8"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Devices.RefuseWaiting(ctx, grant.UserCode, in); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.device_grants WHERE state='pending' AND issued_at>now()-interval '1 minute' AND client_label='In'`); n < 1 {
		t.Fatal("the request is over")
	}
}

// Nobody who waits is made an admin, and a role from before opens nothing: the recovery link is no link for them.
func TestTheAdminLinkOpensNothingForWhoWaits(t *testing.T) {
	s, ctx := testService(t)
	id, email := s.account(t, ctx)
	operator := s.grant(t, ctx, id)
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET status='waiting' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `UPDATE paperboat.users SET status='active' WHERE id=$1 AND status='waiting'`, id)
	})
	var link string
	if err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if _, err = operatorauth.InviteAccountTx(ctx, tx, email, "admin"); !errors.Is(err, operatorauth.ErrNotFound) {
			t.Errorf("made an admin while waiting: %v", err)
		}
		link, err = signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Admin, Email: email, UserID: id, CreatedBy: "test", ExpiresAt: time.Now().Add(time.Hour)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := s.UseLink(ctx, LinkUse{Token: link, Password: testPassword + "!", AdminPanel: true}); !errors.Is(err, signinlinks.ErrInvalid) || out.Operator != nil || out.Session != nil {
		t.Fatalf("%+v %v", out, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.operator_sessions WHERE operator_id=$1`, operator); n != 0 {
		t.Fatalf("%d sessions of the admin panel", n)
	}
}

func TestWhoComesThroughAProviderWaits(t *testing.T) {
	s, ctx := testService(t)
	f := oidclogintest.New(t)
	p := s.provider(t, ctx, f, false, true)
	s.set(t, func(r *signinrules.Rules) {
		r.Registrations, r.RegistrationList = signinrules.RegistrationsList, []string{"*@example.test"}
	})
	come := func(email string) (Outcome, error) {
		f.Claims = map[string]any{"sub": "subject-" + email, "email": email, "email_verified": true, "name": "Lisa"}
		state, browser := s.trip(t, ctx, f, p.ID, PurposeSignIn, "")
		return s.FinishProvider(ctx, p.ID, "code", state, browser, "")
	}
	email := address("oidc")
	for range 2 {
		out, err := come(email)
		waits(t, "provider", out, err)
	}
	var id string
	if err := s.Store.Pool().QueryRow(ctx, `SELECT id FROM paperboat.users WHERE primary_email=$1`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	s.nothingOpen(t, id)
	// An invitation that comes later lets them in: an admin or a team wants them.
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.sign_in_links(token_hash,kind,email,mailed,created_by,expires_at) VALUES($1,'invitation',$2,true,'operator_test',now()+interval '1 day')`, credentials.Hash(uuid.NewString()), email); err != nil {
		t.Fatal(err)
	}
	if out, err := come(email); err != nil || out.State != StateSignedIn {
		t.Fatalf("invited: %+v %v", out, err)
	}
}

func TestAMailedSignUpWaitsOnceConfirmed(t *testing.T) {
	s, ctx := testService(t)
	s.Mail = config.Default().Mail
	t.Cleanup(mailtest.On(t, s.Store))
	s.set(t, everyoneWaits)
	email := address("mailed")
	hash, err := credentials.HashPassword(ctx, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	var link string
	if err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		link, err = signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.ConfirmEmail, Email: email, Mailed: true, CreatedBy: "registration", ExpiresAt: time.Now().Add(time.Hour), Name: "New", PasswordHash: hash, Browser: credentials.Hash("cookie")})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := s.UseLink(ctx, LinkUse{Token: link, Browser: "cookie"})
	waits(t, "confirmed", out, err)
	var id string
	if err = s.Store.Pool().QueryRow(ctx, `SELECT id FROM paperboat.users WHERE primary_email=$1`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err = s.Approve(ctx, "operator_test", id); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE payload->'to' ? $1 AND payload->>'subject'='You can sign in to Paperboat'`, email); n != 1 {
		t.Fatalf("%d mails about the approval", n)
	}
}

func TestAnAdminApprovesOrDeclines(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	id, email := s.waiting(t, ctx)
	s.nothingOpen(t, id)
	if err := s.Approve(ctx, "operator_test", id); err != nil {
		t.Fatal(err)
	}
	if out, err := s.PasswordSignIn(ctx, email, testPassword); err != nil || out.State != StateSignedIn {
		t.Fatalf("approved: %+v %v", out, err)
	}
	for what, act := range map[string]func(context.Context, string, string) error{"approve": s.Approve, "decline": s.Decline} {
		if err := act(ctx, "operator_test", id); err != ErrNotWaiting {
			t.Fatalf("%s somebody who is in: %v", what, err)
		}
	}

	id, email = s.waiting(t, ctx)
	if _, _, err := s.SignUp(ctx, email, "Owner", testPassword); !errors.Is(err, auth.ErrAccountExists) {
		t.Fatalf("the address is taken while they wait: %v", err)
	}
	if err := s.Decline(ctx, "operator_test", id); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND status='deleted'`, id); n != 1 {
		t.Fatal("declined, and the account is still there")
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='user.declined' AND resource_id=$1`, id); n != 1 {
		t.Fatalf("%d events about the decline", n)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.account_deletion_jobs WHERE user_id=$1 AND kind='confirmation_mail'`, id); n != 0 {
		t.Fatal("the address need not be theirs: no mail about the deletion")
	}
	if _, err := s.PasswordSignIn(ctx, email, testPassword); err != ErrWrongCredentials {
		t.Fatalf("declined: %v", err)
	}
	out, _, err := s.SignUp(ctx, email, "Owner", testPassword)
	waits(t, "the address is free again", out, err)
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET status='active' WHERE primary_email=$1`, email); err != nil {
		t.Fatal(err)
	}
}

func TestInvitedPeopleDoNotWait(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	s.account(t, ctx) // fails unless the invitation signs in
	id, _ := s.admin(t, ctx)
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND status='active'`, id); n != 1 {
		t.Fatal("an admin waits")
	}
}

func TestTheTeamForNewPeopleIsJoinedAtTheApproval(t *testing.T) {
	s, ctx := testService(t)
	owner, _ := s.account(t, ctx)
	team := "waiting-" + uuid.NewString()[:8]
	if _, err := s.Teams.Create(ctx, owner, teams.CreateRequest{OperationID: uuid.NewString(), TeamID: team, Name: "New people"}); err != nil {
		t.Fatal(err)
	}
	s.set(t, func(r *signinrules.Rules) { r.Registrations, r.JoinTeamID = signinrules.RegistrationsEveryone, team })
	id, _ := s.waiting(t, ctx)
	member := func() int {
		return s.count(t, `SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active`, team, id)
	}
	if err := s.Teams.InMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		joined, err := auth.ConfirmAddressTx(ctx, tx, id)
		if joined != nil {
			t.Error("joined while waiting")
		}
		return err
	}); err != nil || member() != 0 {
		t.Fatalf("a confirmed address is no approval: %v", err)
	}
	if err := s.Approve(ctx, "operator_test", id); err != nil || member() != 1 {
		t.Fatalf("approved: %d %v", member(), err)
	}
}

func TestAutomaticApprovalLetsInWhoWaitsOnlyWhenAsked(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	id, email := s.waiting(t, ctx)
	rules := signinrules.Default()
	rules.Registrations, rules.AutomaticApproval = signinrules.RegistrationsEveryone, true
	if out, err := s.SaveRules(ctx, "operator_test", rules, false); err != nil || out.Waiting < 1 {
		t.Fatalf("%+v %v", out, err)
	}
	out, err := s.PasswordSignIn(ctx, email, testPassword)
	waits(t, "after the switch", out, err)
	if out, _, err = s.SignUp(ctx, address("new"), "New", testPassword); err != nil || out.State != StateSignedIn {
		t.Fatalf("a new person: %+v %v", out, err)
	}
	var left Left
	for left, err = s.ApproveWaiting(ctx, "operator_test", nil); err == nil && left.Waiting > 0; {
		left, err = s.ApproveWaiting(ctx, "operator_test", &left.Before)
	}
	if err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND status='active'`, id); n != 1 {
		t.Fatal("confirmed, and they still wait")
	}
}

func TestWaitingIsBounded(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	old, _ := s.waiting(t, ctx)
	fresh, _ := s.waiting(t, ctx)
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET created_at=now()-interval '31 days' WHERE id=$1`, old); err != nil {
		t.Fatal(err)
	}
	if err := s.DeclineOld(ctx); err != nil {
		t.Fatal(err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND status='deleted' OR id=$2 AND status='waiting'`, old, fresh); n != 2 {
		t.Fatal("after 30 days they are declined, and nobody before")
	}
	run := "full-" + uuid.NewString()[:8]
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `DELETE FROM paperboat.users WHERE id LIKE $1||'%'`, run)
	})
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT $1||n,$1||n,$1||n||'@example.test','waiting' FROM generate_series(1,1000) n`, run); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SignUp(ctx, address("late"), "Late", testPassword); !errors.Is(err, auth.ErrRegistrationsFull) {
		t.Fatalf("full: %v", err)
	}
	s.account(t, ctx) // an invitation still works
}

// A team invites somebody who waits: they have an account, perhaps without a password, so they sign in, and are let in. Whoever made
// the account need not own the address, so declining it leaves the invitations for the address.
func TestInvitationsAndPeopleWhoWait(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	admin, operator := s.admin(t, ctx)
	team := "waiting-" + uuid.NewString()[:8]
	if _, err := s.Teams.Create(ctx, admin, teams.CreateRequest{OperationID: uuid.NewString(), TeamID: team, Name: "Team"}); err != nil {
		t.Fatal(err)
	}
	id, email := s.waiting(t, ctx)
	out, err := s.Invite(ctx, operator, email, team, "member")
	if err != nil {
		t.Fatal(err)
	}
	link := token(t, out.URL) // the address is not confirmed
	if err = s.Decline(ctx, "operator_test", id); err != nil {
		t.Fatal(err)
	}
	if used, err := s.UseLink(ctx, LinkUse{Token: link, Name: "Owner", Password: testPassword}); err != nil || used.State != StateSignedIn || used.JoinedTeam == nil {
		t.Fatalf("the invitation after the decline: %+v %v", used, err)
	}

	id, email = s.waiting(t, ctx)
	if _, err = s.Store.Pool().Exec(ctx, `UPDATE paperboat.users SET email_verified=true WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if out, err = s.Invite(ctx, operator, email, team, "member"); err != nil || strings.Contains(out.URL, "token=") {
		t.Fatalf("a confirmed address signs in instead: %+v %v", out, err)
	}
	if in, err := s.PasswordSignIn(ctx, email, testPassword); err != nil || in.State != StateSignedIn {
		t.Fatalf("invited: %+v %v", in, err)
	}
}

// Approved without a confirmed address, then invited into the very team that new people join: the invitation takes them in.
func TestAnInvitationIntoTheTeamForNewPeople(t *testing.T) {
	s, ctx := testService(t)
	admin, operator := s.admin(t, ctx)
	team := "waiting-" + uuid.NewString()[:8]
	if _, err := s.Teams.Create(ctx, admin, teams.CreateRequest{OperationID: uuid.NewString(), TeamID: team, Name: "New people"}); err != nil {
		t.Fatal(err)
	}
	s.set(t, func(r *signinrules.Rules) { r.Registrations, r.JoinTeamID = signinrules.RegistrationsEveryone, team })
	id, email := s.waiting(t, ctx)
	if err := s.Approve(ctx, operator, id); err != nil {
		t.Fatal(err)
	}
	out, err := s.Invite(ctx, operator, email, team, "member")
	if err != nil {
		t.Fatal(err)
	}
	used, err := s.UseLink(ctx, LinkUse{Token: token(t, out.URL), Password: testPassword})
	if err != nil || used.State != StateSignedIn || used.JoinedTeam == nil || used.JoinedTeam.ID != team {
		t.Fatalf("%+v %v", used, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2 AND active`, team, id); n != 1 {
		t.Fatal("not in the team")
	}
}

// Whoever is or was in the team for new people keeps that when their address is confirmed later.
func TestConfirmingAnAddressLeavesAMembershipAsItIs(t *testing.T) {
	s, ctx := testService(t)
	owner, _ := s.account(t, ctx)
	team := "waiting-" + uuid.NewString()[:8]
	if _, err := s.Teams.Create(ctx, owner, teams.CreateRequest{OperationID: uuid.NewString(), TeamID: team, Name: "New people"}); err != nil {
		t.Fatal(err)
	}
	s.set(t, func(r *signinrules.Rules) { r.Registrations, r.JoinTeamID = signinrules.RegistrationsEveryone, team })
	for _, active := range []bool{true, false} {
		id, _ := s.waiting(t, ctx)
		if err := s.Approve(ctx, "operator_test", id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',$3)`, team, id, active); err != nil {
			t.Fatal(err)
		}
		if err := s.ConfirmAddress(ctx, "operator_test", id); err != nil {
			t.Fatalf("active %v: %v", active, err)
		}
		if n := s.count(t, `SELECT count(*) FROM paperboat.team_members m JOIN paperboat.users u ON u.id=m.account_id WHERE team_id=$1 AND account_id=$2 AND active=$3 AND u.email_verified`, team, id, active); n != 1 {
			t.Fatalf("active %v: the membership changed, or the address is not confirmed", active)
		}
	}
}

func TestOneNetworkCannotTakeEveryPlace(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	from := func(ip string) context.Context { return audit.WithClient(ctx, audit.Client{IP: ip}) }
	stranger := from("2001:db8:" + uuid.NewString()[:4] + ":1::1")
	s.waiting(t, stranger)
	if _, err := s.Store.Pool().Exec(ctx, `UPDATE paperboat.auth_rate_limits SET request_count=200 WHERE bucket_key='sign-up-waiting:from:'||$1`, addrlimit.Key(audit.ClientFrom(stranger).IP)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SignUp(stranger, address("many"), "Many", testPassword); !errors.Is(err, auth.ErrRegistrationsFull) {
		t.Fatalf("one network: %v", err)
	}
	s.waiting(t, from("192.0.2.7"))

}

func TestDeclineAllLeavesWhoSignsUpMeanwhile(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, everyoneWaits)
	early, _ := s.waiting(t, ctx)
	out, err := s.DeclineWaiting(ctx, "operator_test", nil)
	late, _ := s.waiting(t, ctx)
	for err == nil && out.Waiting > 0 {
		out, err = s.DeclineWaiting(ctx, "operator_test", &out.Before)
	}
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.DeclineWaiting(ctx, "operator_test", &out.Before); err != nil || again.Waiting != 0 || !again.Before.Equal(out.Before) {
		t.Fatalf("%+v %v", again, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE id=$1 AND status='deleted' OR id=$2 AND status='waiting'`, early, late); n != 2 {
		t.Fatal("who waited then is declined, and nobody who came later")
	}
	future := time.Now().Add(time.Hour)
	if _, err = s.DeclineWaiting(ctx, "operator_test", &future); err != ErrInvalid {
		t.Fatalf("a moment in the future: %v", err)
	}
}
