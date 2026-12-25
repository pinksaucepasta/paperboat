package limits

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

func TestTeamLimitsExistOnlyOnTheTeamPlan(t *testing.T) {
	team := ForPlan(Team)
	if team.TeamMembers != 10000 || team.Invitations != 10000 || team.Seats != (Range{Min: 1, Max: 10000}) {
		t.Fatalf("team plan = members %d invitations %d seats %+v, want 10000/10000/1..10000", team.TeamMembers, team.Invitations, team.Seats)
	}
	if team.TeamMembers > vaultprotocol.MaximumTeamMembers {
		t.Fatalf("a team of %d is too large to change its ENV key (%d)", team.TeamMembers, vaultprotocol.MaximumTeamMembers)
	}
	for _, p := range []Plan{Free, Pro} {
		l := ForPlan(p)
		if l.TeamMembers != 0 || l.Invitations != 0 || l.Seats != (Range{}) {
			t.Fatalf("%s has team limits %d/%d/%+v, want none", p, l.TeamMembers, l.Invitations, l.Seats)
		}
	}
	for _, p := range []Plan{Free, Pro, Team} {
		l := ForPlan(p)
		if l.TeamsPerAccount != 128 || l.PendingInvites != 128 || l.VaultMembers != 10000 || l.VaultRotate != 10000 || l.ActiveCredentials != 128 {
			t.Fatalf("%s = %+v, want 128 for teams per account, pending invites, credentials and 10,000 for vault", p, l)
		}
	}
	if ForPlan("unknown") != ForPlan(Free) {
		t.Fatal("an unknown plan does not get free's limits")
	}
}

func TestSetForTestRestores(t *testing.T) {
	t.Run("override", func(t *testing.T) {
		SetForTest(t, Team, func(l *Limits) { l.TeamMembers = 2 })
		if Teams().TeamMembers != 2 {
			t.Fatal("override not applied")
		}
	})
	if Teams().TeamMembers != 10000 {
		t.Fatalf("after the subtest TeamMembers = %d, want 10000", Teams().TeamMembers)
	}
}
