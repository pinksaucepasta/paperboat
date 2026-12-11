package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
)

func TestCovR2HomeCTeamDispatch(t *testing.T) {
	team := api.Team{TeamID: "team_1", Name: "Alpha", MyRole: "owner", MemberCount: 4, Generation: 7}

	t.Run("invite trims the entered email and runs team invite", func(t *testing.T) {
		script := &covR2HomeCScript{t: t,
			actions: []covR2HomeCReply{{pick: "invite"}, {err: selector.ErrCanceled}},
			texts:   []covR2HomeCTextReply{{value: "  person@example.test  "}},
		}
		child := &covR2HomeCChild{}
		parent := covR2HomeCParent(t, nil, script, child)
		if err := actionHomeTeam(parent, team); !errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("actionHomeTeam err = %v, want the final cancel", err)
		}
		covR2HomeCAssertRuns(t, child, [][]string{{"team", "invite", "team_1", "person@example.test"}})
		if child.execs[0].confirming != nil {
			t.Errorf("invite ran through the confirming runner (marker %v), want a plain run", child.execs[0].confirming)
		}
		if !slices.Equal(script.textTitles, []string{"Invite to Alpha"}) {
			t.Errorf("invite prompt titles = %v, want [Invite to Alpha]", script.textTitles)
		}
	})

	t.Run("invite prompt cancel runs nothing", func(t *testing.T) {
		script := &covR2HomeCScript{t: t,
			actions: []covR2HomeCReply{{pick: "invite"}, {err: selector.ErrCanceled}},
			texts:   []covR2HomeCTextReply{{err: prompt.ErrCanceled}},
		}
		child := &covR2HomeCChild{}
		parent := covR2HomeCParent(t, nil, script, child)
		if err := actionHomeTeam(parent, team); !errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("actionHomeTeam err = %v, want the second menu cancel", err)
		}
		covR2HomeCAssertRuns(t, child, nil)
	})

	t.Run("members runs team get for this team", func(t *testing.T) {
		script := &covR2HomeCScript{t: t,
			actions: []covR2HomeCReply{{pick: "members"}, {err: selector.ErrCanceled}},
		}
		child := &covR2HomeCChild{}
		parent := covR2HomeCParent(t, nil, script, child)
		if err := actionHomeTeam(parent, team); !errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("actionHomeTeam err = %v, want the final cancel", err)
		}
		covR2HomeCAssertRuns(t, child, [][]string{{"team", "get", "team_1"}})
	})

	t.Run("leave success runs the confirming runner with the generation and returns", func(t *testing.T) {
		script := &covR2HomeCScript{t: t,
			actions: []covR2HomeCReply{{pick: "leave"}},
		}
		child := &covR2HomeCChild{}
		parent := covR2HomeCParent(t, nil, script, child)
		if err := actionHomeTeam(parent, team); err != nil {
			t.Fatalf("successful leave err = %v, want nil (menu closed)", err)
		}
		covR2HomeCAssertRuns(t, child, [][]string{{"team", "leave", "team_1", "--generation", "7"}})
		if child.execs[0].confirming != true {
			t.Errorf("leave confirmation marker = %v, want true (confirming runner)", child.execs[0].confirming)
		}
	})

	t.Run("leave failure stays in the menu and shows the failure once", func(t *testing.T) {
		script := &covR2HomeCScript{t: t,
			actions: []covR2HomeCReply{{pick: "leave"}, {err: selector.ErrCanceled}},
		}
		// A real server refusal arrives as a typed *api.APIError; a plain error is an
		// unexpected failure whose private text the menu deliberately replaces with the
		// generic line, so it cannot stand in for the server's message here.
		child := &covR2HomeCChild{errs: []error{&api.APIError{Status: http.StatusConflict, Code: "version_conflict", ServerMessage: "leave rejected by the server"}}}
		parent := covR2HomeCParent(t, nil, script, child)
		if err := actionHomeTeam(parent, team); !errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("actionHomeTeam err = %v, want the second menu cancel (failure must not exit the menu)", err)
		}
		covR2HomeCAssertRuns(t, child, [][]string{{"team", "leave", "team_1", "--generation", "7"}})
		if len(child.shown) != 1 || !strings.Contains(child.shown[0], "leave rejected by the server") {
			t.Errorf("failure shown %d times (%q), want exactly once with the server message", len(child.shown), child.shown)
		}
	})

	t.Run("interrupted child result propagates out of the menu", func(t *testing.T) {
		script := &covR2HomeCScript{t: t,
			actions: []covR2HomeCReply{{pick: "members"}},
		}
		child := &covR2HomeCChild{errs: []error{selector.ErrInterrupted}}
		parent := covR2HomeCParent(t, nil, script, child)
		if err := actionHomeTeam(parent, team); !errors.Is(err, selector.ErrInterrupted) {
			t.Fatalf("actionHomeTeam err = %v, want selector.ErrInterrupted", err)
		}
		covR2HomeCAssertRuns(t, child, [][]string{{"team", "get", "team_1"}})
	})

	t.Run("sent opens sent invitations scoped to this team", func(t *testing.T) {
		fake := &covR2HomeCAPI{invitations: []api.TeamInvitation{{InvitationID: "inv_1", TeamID: "team_1", AccountID: "acct_2"}}}
		script := &covR2HomeCScript{t: t,
			actions: []covR2HomeCReply{{pick: "sent"}, {err: selector.ErrCanceled}, {err: selector.ErrCanceled}},
		}
		child := &covR2HomeCChild{}
		parent := covR2HomeCParent(t, fake.client(t), script, child)
		if err := actionHomeTeam(parent, team); !errors.Is(err, selector.ErrCanceled) {
			t.Fatalf("actionHomeTeam err = %v, want the final cancel", err)
		}
		if !slices.Equal(script.actionTitles, []string{"Alpha", "Sent invitations", "Alpha"}) {
			t.Errorf("menu titles = %v, want [Alpha Sent invitations Alpha]", script.actionTitles)
		}
		if got := fake.countPrefix("/v1/teams/team_1/invitations"); got != 1 {
			t.Errorf("sent invitations fetched from the team scope %d times, want 1 (paths %v)", got, fake.recorded())
		}
		covR2HomeCAssertRuns(t, child, nil)
	})
}
