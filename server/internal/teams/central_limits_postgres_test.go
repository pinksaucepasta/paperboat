package teams

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// The member and teams-per-account checks follow package limits, not a constant.
func TestPostgresTeamCapacityFollowsCentralLimits(t *testing.T) {
	f := newPolicyFixture(t)
	capacityFor := func(joiner string) error {
		return f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return capacity(ctx, tx, joiner, f.team) })
	}
	members := f.memberCount()
	var limit *LimitError
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.TeamMembers = members + 1 })
	if err := capacityFor("someone-new"); err != nil {
		t.Fatalf("members limit %d with %d members refused: %v", members+1, members, err)
	}
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.TeamMembers = members })
	if err := capacityFor("someone-new"); !errors.As(err, &limit) || limit.Kind != "member" || limit.Limit != members {
		t.Fatalf("members limit %d with %d members: %v, want a member LimitError", members, members, err)
	}
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.TeamMembers = 10000; l.TeamsPerAccount = 0 })
	if err := capacityFor("someone-new"); !errors.As(err, &limit) || limit.Kind != "team" || limit.Limit != 0 {
		t.Fatalf("teams per account 0: %v, want a team LimitError", err)
	}
}

// The open-invitation check follows package limits: with a limit of 0 a new invitation is refused.
func TestPostgresInvitationLimitFollowsCentralLimit(t *testing.T) {
	f := newPolicyFixture(t)
	check := func() error {
		return f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := checkNewInvitation(ctx, tx, f.team, InviteRequest{Email: "central-limit-new@example.test"})
			return err
		})
	}
	if err := check(); err != nil {
		t.Fatalf("with the default limit a new invitation was refused: %v", err)
	}
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.Invitations = 0 })
	var limit *LimitError
	if err := check(); !errors.As(err, &limit) || limit.Kind != "invitation" || limit.Limit != 0 {
		t.Fatalf("invitations limit 0: %v, want an invitation LimitError", err)
	}
}
