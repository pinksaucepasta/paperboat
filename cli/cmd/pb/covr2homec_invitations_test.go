package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

func TestCovR2HomeCInvitationsConfirmGate(t *testing.T) {
	invitation := api.TeamInvitation{
		InvitationID: "inv_1", TeamID: "team_9", AccountID: "acct_7",
		ExpiresAt: time.Now().Add(48 * time.Hour),
	}
	canceled := selector.ErrCanceled
	tests := []struct {
		name             string
		sent             bool
		team             string
		actions          []covR2HomeCReply
		confirms         []covR2HomeCConfirmReply
		wantRuns         [][]string
		wantConfirmTitle string
		wantPath         string
		wantTitles       []string
	}{
		{
			name:             "received decline refused at the confirm runs nothing",
			actions:          []covR2HomeCReply{{pick: "inv_1"}, {pick: "decline"}, {err: canceled}},
			confirms:         []covR2HomeCConfirmReply{{yes: false}},
			wantRuns:         nil,
			wantConfirmTitle: "Decline invitation?",
			wantPath:         "/v1/team-invitations",
			wantTitles:       []string{"Invitations", "Invitation to team_9", "Invitations"},
		},
		{
			name:             "received accept confirmed runs team accept",
			actions:          []covR2HomeCReply{{pick: "inv_1"}, {pick: "accept"}, {err: canceled}},
			confirms:         []covR2HomeCConfirmReply{{yes: true}},
			wantRuns:         [][]string{{"team", "accept", "inv_1"}},
			wantConfirmTitle: "Accept invitation?",
			wantPath:         "/v1/team-invitations",
			wantTitles:       []string{"Invitations", "Invitation to team_9", "Invitations"},
		},
		{
			name:             "received decline confirmed runs team decline",
			actions:          []covR2HomeCReply{{pick: "inv_1"}, {pick: "decline"}, {err: canceled}},
			confirms:         []covR2HomeCConfirmReply{{yes: true}},
			wantRuns:         [][]string{{"team", "decline", "inv_1"}},
			wantConfirmTitle: "Decline invitation?",
			wantPath:         "/v1/team-invitations",
			wantTitles:       []string{"Invitations", "Invitation to team_9", "Invitations"},
		},
		{
			name:             "confirm canceled runs nothing and returns to the list",
			actions:          []covR2HomeCReply{{pick: "inv_1"}, {pick: "accept"}, {err: canceled}},
			confirms:         []covR2HomeCConfirmReply{{err: prompt.ErrCanceled}},
			wantRuns:         nil,
			wantConfirmTitle: "Accept invitation?",
			wantPath:         "/v1/team-invitations",
			wantTitles:       []string{"Invitations", "Invitation to team_9", "Invitations"},
		},
		{
			name:             "sent confirmed cancels with the team scope and no action choice",
			sent:             true,
			team:             "team_9",
			actions:          []covR2HomeCReply{{pick: "inv_1"}, {err: canceled}},
			confirms:         []covR2HomeCConfirmReply{{yes: true}},
			wantRuns:         [][]string{{"team", "cancel-invite", "team_9", "inv_1"}},
			wantConfirmTitle: "Cancel invitation?",
			wantPath:         "/v1/teams/team_9/invitations",
			wantTitles:       []string{"Sent invitations", "Sent invitations"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &covR2HomeCAPI{invitations: []api.TeamInvitation{invitation}}
			script := &covR2HomeCScript{t: t, actions: tc.actions, confirms: tc.confirms}
			child := &covR2HomeCChild{}
			parent := covR2HomeCParent(t, fake.client(t), script, child)
			if err := actionHomeInvitations(parent, tc.team, tc.sent); !errors.Is(err, selector.ErrCanceled) {
				t.Fatalf("actionHomeInvitations err = %v, want the final list cancel", err)
			}
			covR2HomeCAssertRuns(t, child, tc.wantRuns)
			if !slices.Equal(script.actionTitles, tc.wantTitles) {
				t.Errorf("menu titles = %v, want %v", script.actionTitles, tc.wantTitles)
			}
			if len(script.actionItems) == 0 || !slices.Equal(covR2HomeCIDs(script.actionItems[0]), []string{"inv_1", "refresh"}) {
				t.Fatalf("first invitations menu items = %v, want [inv_1 refresh]", script.actionItems)
			}
			if item := script.actionItems[0][0]; item.Title != "team_9" || !strings.Contains(item.Description, "acct_7 · expires ") {
				t.Errorf("invitation item = %+v, want the team title with inviting account and expiry", item)
			}
			if !slices.Equal(script.confirmTitles, []string{tc.wantConfirmTitle}) {
				t.Errorf("confirm titles = %v, want [%q]", script.confirmTitles, tc.wantConfirmTitle)
			}
			if !slices.Equal(script.confirmDescriptions, []string{"team_9 · acct_7"}) {
				t.Errorf("confirm descriptions = %v, want [team_9 · acct_7]", script.confirmDescriptions)
			}
			if got := fake.countPrefix(tc.wantPath); got != 2 {
				t.Errorf("invitation fetches from %s = %d, want 2 (load, then reload after the action): %v", tc.wantPath, got, fake.recorded())
			}
			if tc.wantPath == "/v1/team-invitations" {
				if first := fake.recorded()[0]; !strings.Contains(first, "owner=mine") || !strings.Contains(first, "state=pending") {
					t.Errorf("received invitations request = %q, want owner=mine pending invitations", first)
				}
			}
		})
	}
}

func TestCovR2HomeCInvitationsBackendError(t *testing.T) {
	sentinel := errors.New("no backend for this command")
	script := &covR2HomeCScript{t: t}
	parent := covR2HomeCParentWithBackend(t, func(*cobra.Command) (*api.Client, error) { return nil, sentinel }, script, nil)
	if err := actionHomeInvitations(parent, "team_9", true); !errors.Is(err, sentinel) {
		t.Fatalf("actionHomeInvitations err = %v, want the backend error", err)
	}
	if len(script.actionTitles) != 0 {
		t.Errorf("invitations menu shown without a backend: %v", script.actionTitles)
	}
}
