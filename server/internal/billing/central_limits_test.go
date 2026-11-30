package billing

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

func TestPaidTeamSeatsFollowCentralRange(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.Seats = limits.Range{Min: 2, Max: 2} })
	in := TeamCreationInput{OperationID: "op", TeamID: "acme", Interval: "month", SuccessURL: "https://x/s", CancelURL: "https://x/c"}
	for _, seats := range []int{1, 3} {
		in.Seats = seats
		if _, err := (&WorkspaceService{}).CreatePaidTeam(context.Background(), "a", "a@example.test", in); !errors.Is(err, ErrTeamCreationInvalid) {
			t.Fatalf("%d seats with range 2..2: %v, want ErrTeamCreationInvalid", seats, err)
		}
	}
}

func TestOverviewReportsCentralLimits(t *testing.T) {
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) {
		l.TeamMembers, l.Invitations, l.Seats, l.TeamsPerAccount = 7, 8, limits.Range{Min: 1, Max: 9}, 4
	})
	team := Workspace{Members: 3, SeatsUsed: 5}
	addProductLimits(&team, true)
	got := team.Limits
	if *got[planlimits.TeamMembers].Limit != 7 || got[planlimits.TeamMembers].Used != 3 || *got[planlimits.Invitations].Limit != 8 || got[planlimits.Invitations].Used != 2 ||
		*got[planlimits.Seats].Limit != 9 || *got[planlimits.Seats].Min != 1 || got[planlimits.Seats].Used != 5 || *got[planlimits.TeamsPerAccount].Limit != 4 {
		t.Fatalf("team overview limits = %+v", got)
	}
	for _, k := range []planlimits.Kind{planlimits.PendingInvites, planlimits.VaultMembers, planlimits.Variables, planlimits.ActiveCredentials, planlimits.VaultRotate} {
		if got[k].Limit == nil || *got[k].Limit != 128 {
			t.Fatalf("%s = %+v, want limit 128", k, got[k])
		}
	}
	personal := Workspace{}
	addProductLimits(&personal, false)
	for _, k := range []planlimits.Kind{planlimits.TeamMembers, planlimits.Invitations, planlimits.Seats} {
		if _, ok := personal.Limits[k]; ok {
			t.Fatalf("a personal (free/pro) overview has %s; teams exist only on the team plan", k)
		}
	}
	if *personal.Limits[planlimits.TeamsPerAccount].Limit != 128 {
		t.Fatalf("personal teams_per_account = %+v", personal.Limits[planlimits.TeamsPerAccount])
	}
}
