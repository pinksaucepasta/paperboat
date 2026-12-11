package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

func TestCovR2HomeCTeamHomeItemsFallbacksAndInvitationRow(t *testing.T) {
	teams := []api.Team{
		{TeamID: "team_1", MemberCount: 3},
		{TeamID: "team_2", Name: "Beta", MyRole: "owner", MemberCount: 9},
	}
	got := teamHomeItems(teams, 0)
	want := []selector.Item{
		{ID: "team_1", Title: "team_1", Description: "member · 3 members"},
		{ID: "team_2", Title: "Beta", Description: "owner · 9 members"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("teamHomeItems with no invitations = %+v, want %+v", got, want)
	}

	got = teamHomeItems(teams, 2)
	want = append(append([]selector.Item(nil), want...), selector.Item{ID: "invitations", Title: "Invitations (2)", Description: "Teams that invited you", Action: true})
	if !slices.Equal(got, want) {
		t.Fatalf("teamHomeItems with 2 invitations = %+v, want %+v", got, want)
	}

	if got := teamHomeItems(nil, 0); len(got) != 0 {
		t.Errorf("no teams and no invitations listed %d items, want 0", len(got))
	}
	if got := teamHomeItems(teams, -1); len(got) != 2 || got[len(got)-1].ID != "team_2" {
		t.Errorf("negative invitation count listed %+v, want just the two teams", got)
	}
}

func TestCovR2HomeCTeamsListFailureSkipsInvitations(t *testing.T) {
	t.Run("team list API error", func(t *testing.T) {
		fake := &covR2HomeCAPI{failTeams: true, invitations: []api.TeamInvitation{{InvitationID: "inv_1", TeamID: "team_9"}}}
		script := &covR2HomeCScript{t: t}
		parent := covR2HomeCParent(t, fake.client(t), script, nil)
		err := actionHomeTeams(parent)
		if err == nil {
			t.Fatal("ListTeams failure must be returned to the caller")
		}
		if errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("ListTeams failure reported as a cancel: %v", err)
		}
		if got := fake.countPrefix("/v1/teams"); got != 1 {
			t.Errorf("team list requests = %d, want 1", got)
		}
		if got := fake.countPrefix("/v1/team-invitations"); got != 0 {
			t.Errorf("invitations fetched %d times after the team list failed, want 0", got)
		}
		if len(script.chooseTitles) != 0 {
			t.Errorf("teams menu shown after the load failed: %v", script.chooseTitles)
		}
	})

	t.Run("backend error", func(t *testing.T) {
		sentinel := errors.New("no backend for this command")
		script := &covR2HomeCScript{t: t}
		parent := covR2HomeCParentWithBackend(t, func(*cobra.Command) (*api.Client, error) { return nil, sentinel }, script, nil)
		if err := actionHomeTeams(parent); !errors.Is(err, sentinel) {
			t.Fatalf("actionHomeTeams err = %v, want the backend error", err)
		}
		if len(script.chooseTitles) != 0 {
			t.Errorf("teams menu shown without a backend: %v", script.chooseTitles)
		}
	})
}

func TestCovR2HomeCTeamsDispatchesTeamAndInvitations(t *testing.T) {
	teams := []api.Team{
		{TeamID: "team_1", MemberCount: 3, Generation: 5},
		{TeamID: "team_2", Name: "Beta", MyRole: "owner", MemberCount: 9, Generation: 7},
	}
	invitations := []api.TeamInvitation{
		{InvitationID: "inv_1", TeamID: "team_9", AccountID: "acct_7"},
		{InvitationID: "inv_2", TeamID: "team_8", AccountID: "acct_7"},
	}

	t.Run("team row opens that exact team", func(t *testing.T) {
		fake := &covR2HomeCAPI{teams: teams, invitations: invitations}
		script := &covR2HomeCScript{t: t,
			chooses: []covR2HomeCReply{{pick: "team_2"}, {err: selector.ErrCanceled}},
			actions: []covR2HomeCReply{{err: selector.ErrCanceled}},
		}
		parent := covR2HomeCParent(t, fake.client(t), script, nil)
		if err := actionHomeTeams(parent); !errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("actionHomeTeams err = %v, want the final cancel", err)
		}
		if !slices.Equal(script.chooseTitles, []string{"Teams", "Teams"}) {
			t.Fatalf("teams menu titles = %v, want two Teams listings (reload after the team cancel)", script.chooseTitles)
		}
		if len(script.chooseItems) == 0 || !slices.Equal(covR2HomeCIDs(script.chooseItems[0]), []string{"team_1", "team_2", "invitations"}) {
			t.Fatalf("first teams menu ids = %v, want [team_1 team_2 invitations]", script.chooseItems)
		}
		if title := script.chooseItems[0][2].Title; title != "Invitations (2)" {
			t.Errorf("invitations row title = %q, want %q", title, "Invitations (2)")
		}
		if script.chooseEmpties[0] != "You are not in a team yet." {
			t.Errorf("teams menu empty text = %q", script.chooseEmpties[0])
		}
		if !slices.Equal(script.actionTitles, []string{"Beta"}) {
			t.Fatalf("team menu opened for %v, want only Beta (team_2 by name)", script.actionTitles)
		}
		if got := covR2HomeCIDs(script.actionItems[0]); !slices.Equal(got, []string{"members", "invite", "sent", "leave"}) {
			t.Errorf("team menu ids = %v", got)
		}
		wantPaths := []string{"/v1/teams", "/v1/team-invitations", "/v1/teams", "/v1/team-invitations"}
		if got := fake.pathNames(); !slices.Equal(got, wantPaths) {
			t.Errorf("API request paths = %v, want %v", got, wantPaths)
		}
		if first := fake.recorded()[1]; !strings.Contains(first, "owner=mine") || !strings.Contains(first, "state=pending") {
			t.Errorf("received invitations request = %q, want owner=mine pending invitations", first)
		}
	})

	t.Run("invitations row opens received invitations", func(t *testing.T) {
		fake := &covR2HomeCAPI{teams: teams, invitations: invitations}
		script := &covR2HomeCScript{t: t,
			chooses: []covR2HomeCReply{{pick: "invitations"}, {err: selector.ErrCanceled}},
			actions: []covR2HomeCReply{{err: selector.ErrCanceled}},
		}
		parent := covR2HomeCParent(t, fake.client(t), script, nil)
		if err := actionHomeTeams(parent); !errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("actionHomeTeams err = %v, want the final cancel", err)
		}
		if !slices.Equal(script.actionTitles, []string{"Invitations"}) {
			t.Fatalf("invitations menu titles = %v, want [Invitations] (received, not sent)", script.actionTitles)
		}
		if len(script.actionItems) == 0 {
			t.Fatal("invitations menu was never offered")
		}
		if got := covR2HomeCIDs(script.actionItems[0]); !slices.Equal(got, []string{"inv_1", "inv_2", "refresh"}) {
			t.Errorf("invitations menu ids = %v, want [inv_1 inv_2 refresh]", got)
		}
		if item := script.actionItems[0][0]; item.Title != "team_9" || !strings.Contains(item.Description, "acct_7 · expires ") {
			t.Errorf("first invitation item = %+v, want team_9 with the inviting account and expiry", item)
		}
		wantPaths := []string{"/v1/teams", "/v1/team-invitations", "/v1/team-invitations", "/v1/teams", "/v1/team-invitations"}
		if got := fake.pathNames(); !slices.Equal(got, wantPaths) {
			t.Errorf("API request paths = %v, want %v", got, wantPaths)
		}
	})
}
