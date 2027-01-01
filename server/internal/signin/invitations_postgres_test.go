package signin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

// invited is what the panel lists for a search.
func (s *Service) invited(t *testing.T, ctx context.Context, admin, search string) []operator.Invitation {
	t.Helper()
	v, err := operator.NewService(s.Store).Read(ctx, auth.User{ID: admin}, "invitations", url.Values{"q": {search}}.Encode(), "", 50)
	if err != nil {
		t.Fatal(err)
	}
	return v.(operator.InvitationPage).Items
}

func (s *Service) newTeam(t *testing.T, ctx context.Context, owner string) string {
	t.Helper()
	team := "invites-" + uuid.NewString()[:8]
	if _, err := s.Teams.Create(ctx, owner, teams.CreateRequest{TeamID: team, Name: "Team " + team, OperationID: "create-" + team}); err != nil {
		t.Fatal(err)
	}
	return team
}

func TestAnAdminListsAndRevokesInvitations(t *testing.T) {
	s, ctx := testService(t)
	person, admin := s.admin(t, ctx)
	team := s.newTeam(t, ctx, person)
	for _, into := range []string{"", team} {
		email := address("invited")
		out, err := s.Invite(ctx, admin, email, into, "")
		if err != nil {
			t.Fatal(err)
		}
		old := token(t, out.URL)
		found := s.invited(t, ctx, admin, strings.ToUpper(email[:16]))
		if len(found) != 1 || found[0].Email != email || found[0].TeamID != into || (found[0].TeamName != "") != (into != "") ||
			found[0].SentAt.IsZero() || !found[0].ExpiresAt.After(found[0].SentAt) {
			t.Fatalf("into %q: %+v", into, found)
		}
		if raw, _ := json.Marshal(found); strings.Contains(string(raw), old) || strings.Contains(string(raw), hex.EncodeToString(credentials.Hash(old))) {
			t.Fatal("the list holds the link, or the hash it is stored by")
		}
		// A new link: still one invitation, and the old link is refused.
		if out, err = s.Invite(ctx, admin, email, into, ""); err != nil {
			t.Fatal(err)
		}
		if _, err = s.InspectLink(ctx, old, ""); !errors.Is(err, signinlinks.ErrInvalid) {
			t.Fatalf("the old link: %v", err)
		}
		if found = s.invited(t, ctx, admin, email); len(found) != 1 {
			t.Fatalf("after a new link: %+v", found)
		}
		if err = s.RevokeInvitation(ctx, admin, found[0].ID); err != nil {
			t.Fatal(err)
		}
		if left := s.invited(t, ctx, admin, email); len(left) != 0 {
			t.Fatalf("after the revoke: %+v", left)
		}
		if _, err = s.UseLink(ctx, LinkUse{Token: token(t, out.URL), Name: "Lisa", Password: testPassword}); !errors.Is(err, signinlinks.ErrInvalid) {
			t.Fatalf("a revoked link: %v", err)
		}
		if err = s.RevokeInvitation(ctx, admin, found[0].ID); err != ErrInvitationClosed {
			t.Fatalf("a second revoke: %v", err)
		}
		if n := s.count(t, `SELECT count(*) FROM paperboat.users WHERE primary_email=$1`, email); n != 0 {
			t.Fatal("a revoked invitation made an account")
		}
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='user.invitation_revoked' AND actor_user_id=$1`, admin); n != 2 {
		t.Fatalf("%d audit events", n)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.team_invitations WHERE team_id=$1 AND cancelled_at IS NULL`, team); n != 0 {
		t.Fatal("the team still holds a place for them")
	}
}

func TestOnlyOpenInvitationsOfAdminsAreListed(t *testing.T) {
	s, ctx := testService(t)
	_, admin := s.admin(t, ctx)
	// Accepted: the account has the address.
	id, email := s.account(t, ctx)
	if found := s.invited(t, ctx, admin, email); len(found) != 0 {
		t.Fatalf("accepted: %+v", found)
	}
	// Expired, to the server and into a team.
	team := s.newTeam(t, ctx, id)
	expired := address("expired")
	for _, into := range []string{"", team} {
		if _, err := s.Invite(ctx, admin, expired, into, ""); err != nil {
			t.Fatal(err)
		}
	}
	ids := s.invited(t, ctx, admin, expired)
	if len(ids) != 2 {
		t.Fatalf("%+v", ids)
	}
	for _, query := range []string{`UPDATE paperboat.sign_in_links SET expires_at=now() WHERE email=$1`, `UPDATE paperboat.team_invitations SET expires_at=now() WHERE recipient_email=$1`} {
		if _, err := s.Store.Pool().Exec(ctx, query, expired); err != nil {
			t.Fatal(err)
		}
	}
	if found := s.invited(t, ctx, admin, expired); len(found) != 0 {
		t.Fatalf("expired: %+v", found)
	}
	for _, each := range ids {
		if err := s.RevokeInvitation(ctx, admin, each.ID); err != ErrInvitationClosed {
			t.Fatalf("revoke an expired one: %v", err)
		}
	}
	// A team owner's own invitation is the team's, until an admin invites the same person to it.
	theirs := address("theirs")
	var generation uint64
	if err := s.Store.Pool().QueryRow(ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, team).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	made, err := s.Teams.Invite(ctx, id, team, teams.InviteRequest{OperationID: "invite-" + team, ExpectedGeneration: generation, Email: theirs})
	if err != nil {
		t.Fatal(err)
	}
	if found := s.invited(t, ctx, admin, theirs); len(found) != 0 {
		t.Fatalf("a team owner's: %+v", found)
	}
	if err = s.RevokeInvitation(ctx, admin, made.InvitationID); err != ErrInvitationClosed {
		t.Fatalf("revoke a team owner's: %v", err)
	}
	if _, err = s.Invite(ctx, admin, theirs, team, ""); err != nil {
		t.Fatal(err)
	}
	if found := s.invited(t, ctx, admin, theirs); len(found) != 1 || found[0].ID != made.InvitationID {
		t.Fatalf("invited by an admin too: %+v", found)
	}
}

// With mail, a new link is mailed at once, also right after the first one.
func TestANewInvitationLinkIsMailedAtOnce(t *testing.T) {
	s, ctx := testService(t)
	s.Mail = config.Default().Mail
	person, admin := s.admin(t, ctx)
	team := s.newTeam(t, ctx, person)
	t.Cleanup(mailtest.On(t, s.Store))
	email := address("mailed")
	var mails [2]string
	for n := range mails {
		out, err := s.Invite(ctx, admin, email, team, "")
		if err != nil || !out.Mailed || out.URL == "" {
			t.Fatalf("%+v %v", out, err)
		}
		// The queue keeps one mail for an invitation: the newest, which has the link that works.
		if err = s.Store.Pool().QueryRow(ctx, `SELECT mail_id FROM paperboat.transactional_mail_outbox WHERE payload->'to' ? $1`, email).Scan(&mails[n]); err != nil {
			t.Fatal(err)
		}
	}
	if mails[0] == mails[1] {
		t.Fatal("the new link was not mailed")
	}
}

func TestAcceptAndRevokeAtTheSameTime(t *testing.T) {
	s, ctx := testService(t)
	s.set(t, func(*signinrules.Rules) {})
	person, admin := s.admin(t, ctx)
	team := s.newTeam(t, ctx, person)
	for i := range 6 {
		into := []string{"", team}[i%2]
		email := address("race")
		out, err := s.Invite(ctx, admin, email, into, "")
		if err != nil {
			t.Fatal(err)
		}
		id := s.invited(t, ctx, admin, email)[0].ID
		var used, revoked error
		var both sync.WaitGroup
		both.Go(func() {
			_, used = s.UseLink(ctx, LinkUse{Token: token(t, out.URL), Name: "Lisa", Password: testPassword})
		})
		both.Go(func() { revoked = s.RevokeInvitation(ctx, admin, id) })
		both.Wait()
		accounts := s.count(t, `SELECT count(*) FROM paperboat.users WHERE primary_email=$1`, email)
		members := s.count(t, `SELECT count(*) FROM paperboat.team_members m JOIN paperboat.users u ON u.id=m.account_id WHERE u.primary_email=$1 AND m.active`, email)
		accepted := used == nil && revoked == ErrInvitationClosed && accounts == 1 && (members == 1) == (into != "")
		taken := errors.Is(used, signinlinks.ErrInvalid) && revoked == nil && accounts == 0 && members == 0
		if accepted == taken {
			t.Fatalf("into %q: use %v, revoke %v, %d accounts, %d members", into, used, revoked, accounts, members)
		}
	}
}

func TestOnlyAdminsReadInvitations(t *testing.T) {
	s, ctx := testService(t)
	id, _ := s.account(t, ctx)
	reads := operator.NewService(s.Store)
	if _, err := reads.Read(ctx, auth.User{ID: id}, "invitations", "", "", 50); !errors.Is(err, operator.ErrForbidden) {
		t.Fatalf("a user: %v", err)
	}
	staff := "operator_" + uuid.NewString()[:8]
	if _, err := s.Store.Pool().Exec(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash,role,status) VALUES($1,$1||'@test.invalid','unused test login','support','active')`, staff); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.Store.Pool().Exec(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, staff)
	})
	if _, err := reads.Read(ctx, auth.User{ID: staff}, "invitations", "", "", 50); !errors.Is(err, operator.ErrForbidden) {
		t.Fatalf("support: %v", err)
	}
}

// The mail of a revoked invitation does not stand in the way of the next one's.
func TestInvitedAgainAfterARevokeIsMailed(t *testing.T) {
	s, ctx := testService(t)
	s.Mail = config.Default().Mail
	person, admin := s.admin(t, ctx)
	team := s.newTeam(t, ctx, person)
	t.Cleanup(mailtest.On(t, s.Store))
	email := address("again")
	if _, err := s.Invite(ctx, admin, email, team, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeInvitation(ctx, admin, s.invited(t, ctx, admin, email)[0].ID); err != nil {
		t.Fatal(err)
	}
	// Mailed or not, the server's admin gets the link to copy.
	if out, err := s.Invite(ctx, admin, email, team, ""); err != nil || !out.Mailed || out.URL == "" {
		t.Fatalf("%+v %v", out, err)
	}
	if n := s.count(t, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE invitation_id=$1`, s.invited(t, ctx, admin, email)[0].ID); n != 1 {
		t.Fatalf("%d mails for the new invitation", n)
	}
}

func TestWhoWaitsGetsANewInvitationLink(t *testing.T) {
	s, ctx := testService(t)
	_, admin := s.admin(t, ctx)
	s.set(t, everyoneWaits)
	_, email := s.waiting(t, ctx)
	out, err := s.Invite(ctx, admin, email, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if found := s.invited(t, ctx, admin, email); len(found) != 1 {
		t.Fatalf("%+v", found)
	}
	if used, err := s.UseLink(ctx, LinkUse{Token: token(t, out.URL), Password: testPassword}); err != nil || used.State != StateSignedIn {
		t.Fatalf("%+v %v", used, err)
	}
}

// Whoever got a confirmed account another way needs no link any more, and the old one ends all the same.
func TestANewTeamLinkEndsTheOldOneOfWhoHasAnAccount(t *testing.T) {
	s, ctx := testService(t)
	person, admin := s.admin(t, ctx)
	team := s.newTeam(t, ctx, person)
	email := address("known")
	first, err := s.Invite(ctx, admin, email, team, "")
	if err != nil {
		t.Fatal(err)
	}
	server, err := s.Invite(ctx, admin, email, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UseLink(ctx, LinkUse{Token: token(t, server.URL), Name: "Lisa", Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.InspectLink(ctx, token(t, first.URL), ""); err != nil {
		t.Fatalf("before the new link: %v", err)
	}
	if _, err = s.Invite(ctx, admin, email, team, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = s.InspectLink(ctx, token(t, first.URL), ""); !errors.Is(err, signinlinks.ErrInvalid) {
		t.Fatalf("the old link: %v", err)
	}
}
