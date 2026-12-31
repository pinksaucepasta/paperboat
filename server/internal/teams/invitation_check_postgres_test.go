package teams

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
)

// Before seats are paid, each address is answered as Invite would: spelling, open invitations, members, domains and limits.
func TestCheckInvitationsAnswersLikeInvitePostgres(t *testing.T) {
	f := newPolicyFixture(t)
	f.exec(`UPDATE paperboat.users SET email_verified=true WHERE id=$1`, f.member)
	f.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) VALUES('chk_'||$1,$1,'open@example.test',$2,now()+interval '1 day','member'),('chka_'||$1,$1,'boss@example.test',$2,now()+interval '1 day','admin')`, f.team, f.owner)
	t.Cleanup(func() {
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.team_invitations WHERE team_id=$1`, f.team)
	})
	// Somebody else's team change does not hold it up, nor it theirs.
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = f.service.inMembershipTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := LockTeam(ctx, tx, f.team); err != nil {
				return err
			}
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	quick, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	_, err := f.service.CheckInvitations(quick, f.owner, f.team, InvitationCheckRequest{Emails: []string{"new@example.test"}})
	cancel()
	close(release)
	if err != nil {
		t.Fatalf("while a team change runs: %v", err)
	}
	count := func() (n int) {
		t.Helper()
		if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.team_invitations WHERE team_id=$1`, f.team).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(account string, want map[string]error, seats int, emails ...string) {
		t.Helper()
		out, err := f.service.CheckInvitations(f.ctx, account, f.team, InvitationCheckRequest{Emails: emails})
		if err != nil || len(out) != len(emails) {
			t.Fatalf("%+v %v", out, err)
		}
		for i, c := range out {
			if c.Email != emails[i] || !errors.Is(c.Refused, want[c.Email]) || c.Refused != nil && c.Seat {
				t.Errorf("%s: %+v, want %v", emails[i], c, want[c.Email])
			}
			if c.Seat {
				seats--
			}
		}
		if seats != 0 {
			t.Errorf("%v: %d seats off: %+v", emails, seats, out)
		}
	}
	// Two spellings of one new address take one seat; an open invitation none.
	check(f.owner, map[string]error{f.member + "+x@example.test": ErrAlreadyMember, "*@example.test": emailpolicy.ErrInvalid}, 1,
		"new@example.test", "New+again@example.test", "open+work@example.test", f.member+"+x@example.test", "*@example.test")
	// An admin cannot send an admin's invitation again.
	check(f.admin, map[string]error{"boss@example.test": ErrForbidden}, 1, "boss@example.test", "new@example.test")
	if n := count(); n != 2 {
		t.Fatalf("checking kept %d invitations", n)
	}
	if _, err := f.service.CheckInvitations(f.ctx, f.member, f.team, InvitationCheckRequest{Emails: []string{"new@example.test"}}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a plain member: %v", err)
	}
	// One place left: the second new address meets the limit.
	f.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) SELECT 'chk'||i||$1,$1,'p'||i||'@example.test',$2,now()+interval '1 day','member' FROM generate_series(1,$3::int) i`, f.team, f.owner, MaximumInvitations()-3)
	check(f.owner, map[string]error{"second@example.test": ErrLimit}, 1, "first@example.test", "second@example.test")
	f.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, f.team)
	check(f.owner, map[string]error{"new@example.test": ErrDomainNotVerified}, 0, "new@example.test")
}
