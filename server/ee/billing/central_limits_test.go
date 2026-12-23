package billing

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

func TestPaidTeamSeatsFollowCentralRange(t *testing.T) {
	seatsRange := limits.Teams().Seats
	in := TeamCreationInput{OperationID: "op", TeamID: "acme", Interval: "month", SuccessURL: "https://x/s", CancelURL: "https://x/c"}
	for _, seats := range []int{seatsRange.Min - 1, seatsRange.Max + 1} {
		in.Seats = seats
		if _, err := (&WorkspaceService{}).CreatePaidTeam(context.Background(), "a", "a@example.test", in); !errors.Is(err, ErrTeamCreationInvalid) {
			t.Fatalf("%d seats with range %d..%d: %v, want ErrTeamCreationInvalid", seats, seatsRange.Min, seatsRange.Max, err)
		}
	}
}

func TestOverviewReportsCentralLimits(t *testing.T) {
	central := limits.Teams()
	team := Workspace{Members: 3, SeatsUsed: 5}
	addProductLimits(&team, true)
	got := team.Limits
	if *got[planlimits.TeamMembers].Limit != central.TeamMembers || got[planlimits.TeamMembers].Used != 3 || *got[planlimits.Invitations].Limit != central.Invitations || got[planlimits.Invitations].Used != 2 ||
		*got[planlimits.Seats].Limit != central.Seats.Max || *got[planlimits.Seats].Min != central.Seats.Min || got[planlimits.Seats].Used != 5 || *got[planlimits.TeamsPerAccount].Limit != central.TeamsPerAccount {
		t.Fatalf("team overview limits = %+v, central = %+v", got, central)
	}
	for k, want := range map[planlimits.Kind]int{planlimits.PendingInvites: central.PendingInvites, planlimits.VaultMembers: central.VaultMembers, planlimits.Variables: central.Variables, planlimits.ActiveCredentials: central.ActiveCredentials, planlimits.VaultRotate: central.VaultRotate} {
		if got[k].Limit == nil || *got[k].Limit != want {
			t.Fatalf("%s = %+v, want limit %d (server/internal/limits)", k, got[k], want)
		}
	}
	personal := Workspace{}
	addProductLimits(&personal, false)
	for _, k := range []planlimits.Kind{planlimits.TeamMembers, planlimits.Invitations, planlimits.Seats} {
		if _, ok := personal.Limits[k]; ok {
			t.Fatalf("a personal (free/pro) overview has %s; teams exist only on the team plan", k)
		}
	}
	if *personal.Limits[planlimits.TeamsPerAccount].Limit != limits.ForPlan(limits.Free).TeamsPerAccount {
		t.Fatalf("personal teams_per_account = %+v", personal.Limits[planlimits.TeamsPerAccount])
	}
}
