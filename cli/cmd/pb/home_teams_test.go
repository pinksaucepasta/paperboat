package main

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

func teamsScript(t *testing.T, fake *covR2HomeCAPI, steps ...menuStep) (*menuScript, *cobra.Command) {
	t.Helper()
	script := &menuScript{t: t, steps: steps, answers: map[string]string{}}
	command := script.command(t.Context())
	client := fake.client(t)
	command.SetContext(withHomeDependencies(command.Context(), func(d *homeDependencies) {
		d.backend = func(*cobra.Command) (*api.Client, error) { return client, nil }
		d.choose = defaultChooseHomeAction
	}))
	return script, command
}

func wantCanceled(t *testing.T, err error) {
	t.Helper()
	if !interactiveCanceled(err) {
		t.Fatalf("err = %v, want the menu closed with Esc", err)
	}
}

func TestTeamsListInvitationsFirst(t *testing.T) {
	fake := &covR2HomeCAPI{
		teams:       []api.Team{{TeamID: "team_1", MemberCount: 1}, {TeamID: "team_2", Name: "Beta", MyRole: "owner", MemberCount: 9, Suspended: true}},
		invitations: []api.TeamInvitation{{InvitationID: "inv_1", TeamID: "team_9", CreatedByEmail: "ana@example.test", ExpiresAt: time.Now().Add(48 * time.Hour)}},
	}
	script, command := teamsScript(t, fake, menuStep{pick: "team_2"}, menuStep{cancel: true}, menuStep{pick: "invitations"}, menuStep{cancel: true})
	wantCanceled(t, actionHomeTeams(command))
	// The only invitation opens its question at once.
	if want := []string{"Teams", "Beta", "Teams", "Invitation to team_9", "Teams"}; !slices.Equal(script.titles, want) {
		t.Fatalf("screens = %v, want %v", script.titles, want)
	}
	rows := script.menus[0].Items
	if ids := itemIDs(rows); !slices.Equal(ids, []string{"invitations", "team_1", "team_2"}) {
		t.Errorf("rows = %v", ids)
	}
	if rows[0].Title != "Invitations (1)" || rows[1].Title != "team_1" || rows[1].Description != "member · 1 member" || rows[2].Description != "owner · 9 members · suspended" {
		t.Errorf("rows = %+v", rows)
	}
	if ids := itemIDs(script.menus[1].Items); !slices.Equal(ids, []string{"members", "access", "leave"}) {
		t.Errorf("team menu = %v", ids)
	}
	if about := script.menus[3].Subtitle; !strings.HasPrefix(about, "from ana@example.test · expires ") {
		t.Errorf("invitation says %q, want who invited and the expiry", about)
	}
	received := slices.IndexFunc(fake.recorded(), func(path string) bool { return strings.HasPrefix(path, "/v1/team-invitations") })
	if path := fake.recorded()[received]; !strings.Contains(path, "owner=mine") || !strings.Contains(path, "state=pending") {
		t.Errorf("received invitations request = %q, want owner=mine pending invitations", path)
	}
	if teamHomeItems(nil, 0) == nil || len(teamHomeItems(nil, 0)) != 0 {
		t.Error("no teams and no invitations must list nothing")
	}
}

func TestTeamsLoadFailureIsReturned(t *testing.T) {
	script, command := teamsScript(t, &covR2HomeCAPI{failTeams: true})
	if err := actionHomeTeams(command); err == nil || errors.Is(err, selector.ErrCanceled) {
		t.Fatalf("err = %v, want the failure to list teams", err)
	}
	sentinel := errors.New("no backend for this command")
	command.SetContext(withHomeDependencies(command.Context(), func(d *homeDependencies) {
		d.backend = func(*cobra.Command) (*api.Client, error) { return nil, sentinel }
	}))
	for _, open := range []func() error{
		func() error { return actionHomeTeams(command) },
		func() error { return actionHomeInvitations(command) },
		func() error { return actionHomeMembers(command, api.Team{TeamID: "team_9"}) },
	} {
		if err := open(); !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want the backend error", err)
		}
	}
	if len(script.titles) != 0 {
		t.Errorf("menus shown after the load failed: %v", script.titles)
	}
}

// Every change runs without --generation: the command reads the team's own. The menu once ran `pb team invite` without
// the flag the command then required, so Invite always failed.
func TestTeamMenuRunsTeamCommands(t *testing.T) {
	team := api.Team{TeamID: "team_1", Name: "Alpha", MyRole: "owner", Generation: 7}
	invitations := []api.TeamInvitation{{InvitationID: "inv_1", TeamID: "team_1", Email: "new@example.test"}}
	for name, test := range map[string]struct {
		steps []menuStep
		yes   bool
		runs  [][]string
		asked []string
	}{
		"invite":            {steps: []menuStep{{pick: "members"}, {pick: "invite"}, {cancel: true}}, runs: [][]string{{"team", "invite", "team_1", "person@example.test"}}},
		"access":            {steps: []menuStep{{pick: "access"}}, runs: [][]string{{"team", "get", "team_1"}}},
		"cancel invitation": {steps: []menuStep{{pick: "members"}, {pick: "invited:inv_1"}, {cancel: true}}, yes: true, runs: [][]string{{"team", "cancel-invite", "team_1", "inv_1"}}, asked: []string{"Cancel the invitation?"}},
		"keep invitation":   {steps: []menuStep{{pick: "members"}, {pick: "invited:inv_1"}, {cancel: true}}, asked: []string{"Cancel the invitation?"}},
		"stay":              {steps: []menuStep{{pick: "leave"}}, asked: []string{"Leave Alpha?"}},
		"change role":       {steps: []menuStep{{pick: "members"}, {pick: "acct_2"}, {pick: "auditor"}, {cancel: true}}, runs: [][]string{{"team", "role", "team_1", "acct_2", "auditor"}}},
		"remove member":     {steps: []menuStep{{pick: "members"}, {pick: "acct_2"}, {pick: "remove"}, {cancel: true}}, yes: true, runs: [][]string{{"team", "remove", "team_1", "acct_2"}}, asked: []string{"Remove Ana?"}},
		"keep member":       {steps: []menuStep{{pick: "members"}, {pick: "acct_2"}, {pick: "remove"}, {cancel: true}}, asked: []string{"Remove Ana?"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &covR2HomeCAPI{invitations: invitations, members: []api.TeamMember{{AccountID: "acct_2", DisplayName: "Ana", Email: "ana@example.test", Role: "member", Active: true}, {AccountID: "acct_3", Role: "member"}}}
			script, command := teamsScript(t, fake, test.steps...)
			script.yes, script.answers["Invite to Alpha"] = test.yes, "  person@example.test  "
			wantCanceled(t, actionHomeTeam(command, team))
			if len(script.runs) != len(test.runs) || len(test.runs) > 0 && !reflect.DeepEqual(script.runs, test.runs) {
				t.Errorf("ran %v, want %v", script.runs, test.runs)
			}
			if !slices.Equal(script.asked, test.asked) {
				t.Errorf("asked %v, want %v", script.asked, test.asked)
			}
		})
	}
}

// A key pasted for a team's repository stays on a removed member's computer, so removing them says so, only then.
func TestRemovingAMemberNamesTheKeysTheyHad(t *testing.T) {
	const kept = "Their computer has the key to acme/config. You can replace it on GitHub."
	for _, byKey := range []bool{true, false} {
		fake := &covR2HomeCAPI{members: []api.TeamMember{{AccountID: "acct_2", DisplayName: "Ana", Role: "member", Active: true}},
			keyed: []api.TeamRepository{{DisplayName: "acme/config", AccessToken: byKey}, {DisplayName: "acme/app"}}}
		script, command := teamsScript(t, fake, menuStep{pick: "acct_2"}, menuStep{pick: "remove"}, menuStep{cancel: true})
		wantCanceled(t, actionHomeMembers(command, api.Team{TeamID: "team_1", MyRole: "owner"}))
		if strings.Contains(script.explained, kept) != byKey {
			t.Errorf("connected with a key %t: %q", byKey, script.explained)
		}
	}
}

func TestTeamMembersAreNamedAndReadOnlyForMembers(t *testing.T) {
	fake := &covR2HomeCAPI{members: []api.TeamMember{{AccountID: "acct_2", DisplayName: "Ana", Email: "ana@example.test", Role: "admin", Active: true}, {AccountID: "acct_3", Role: "member"}}}
	script, command := teamsScript(t, fake, menuStep{pick: "acct_2"})
	wantCanceled(t, actionHomeMembers(command, api.Team{TeamID: "team_1", MyRole: "member"}))
	if rows := script.menus[0].Items; len(rows) != 1 || rows[0].Title != "Ana" || rows[0].Description != "admin · ana@example.test" {
		t.Errorf("rows = %+v, want only the active member, by name", rows)
	}
	if want := []string{"team_1 members", "team_1 members"}; !slices.Equal(script.titles, want) || len(script.runs) != 0 {
		t.Errorf("a plain member was offered changes: %v %v", script.titles, script.runs)
	}
}

func TestLeaveTeamClosesItsMenuAndFailuresStay(t *testing.T) {
	team := api.Team{TeamID: "team_1", MyRole: "member"}
	script, command := teamsScript(t, &covR2HomeCAPI{}, menuStep{pick: "leave"})
	script.yes = true
	if err := actionHomeTeam(command, team); err != nil {
		t.Fatalf("leaving = %v, want the team's menu closed", err)
	}
	if want := [][]string{{"team", "leave", "team_1"}}; !reflect.DeepEqual(script.runs, want) {
		t.Fatalf("ran %v", script.runs)
	}

	script, command = teamsScript(t, &covR2HomeCAPI{}, menuStep{pick: "leave"})
	script.yes = true
	script.output = func([]string) (string, error) {
		return "", &api.APIError{Status: http.StatusConflict, Code: "version_conflict", ServerMessage: "leave rejected by the server"}
	}
	wantCanceled(t, actionHomeTeam(command, team))
	if len(script.shown) != 1 || len(script.titles) != 2 {
		t.Errorf("failure shown %d times over menus %v, want once and the menu again", len(script.shown), script.titles)
	}

	script, command = teamsScript(t, &covR2HomeCAPI{}, menuStep{pick: "access"})
	script.output = func([]string) (string, error) { return "", selector.ErrInterrupted }
	if err := actionHomeTeam(command, team); !errors.Is(err, selector.ErrInterrupted) {
		t.Fatalf("err = %v, want Ctrl+C to leave every menu", err)
	}
}

func TestReceivedInvitationAnswers(t *testing.T) {
	for name, test := range map[string]struct {
		pick  string
		yes   bool
		runs  int
		asked []string
	}{
		"accept":       {pick: "accept", runs: 1},
		"decline":      {pick: "decline", yes: true, runs: 1, asked: []string{"Decline the invitation?"}},
		"keep waiting": {pick: "decline", asked: []string{"Decline the invitation?"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &covR2HomeCAPI{invitations: []api.TeamInvitation{{InvitationID: "inv_1", TeamID: "team_9"}}}
			script, command := teamsScript(t, fake, menuStep{pick: test.pick})
			script.yes = test.yes
			wantCanceled(t, actionHomeInvitations(command))
			if len(script.runs) != test.runs || test.runs == 1 && !slices.Equal(script.runs[0], []string{"team", test.pick, "inv_1"}) {
				t.Errorf("ran %v", script.runs)
			}
			if !slices.Equal(script.asked, test.asked) {
				t.Errorf("asked %v, want %v", script.asked, test.asked)
			}
			loads := 1
			if test.runs == 1 {
				loads = 2 // an answered invitation is looked up again
			}
			if got := fake.countPrefix("/v1/team-invitations"); got != loads {
				t.Errorf("invitations loaded %d times, want %d", got, loads)
			}
		})
	}
}

func TestInboxNamesSenderAndFiles(t *testing.T) {
	request := api.TeamInboxRequest{RequestID: "req_1", SenderAccount: "acct_2", SenderName: "Ana", DecisionGeneration: 4, FileCount: 2, TotalBytes: 2 << 20, Files: []api.TeamInboxFile{{Basename: "report.pdf", Size: 1 << 20}, {Basename: "b.txt", Size: 1 << 20}}}
	row := teamInboxItems([]api.TeamInboxRequest{request})[0]
	if !strings.HasPrefix(row.Title, "report.pdf and 1 more, ") || !strings.HasPrefix(row.Description, "from Ana · expires ") {
		t.Errorf("row = %+v", row)
	}
	unnamed := request
	unnamed.SenderName = ""
	if row := teamInboxItems([]api.TeamInboxRequest{unnamed})[0]; !strings.HasPrefix(row.Description, "from a teammate · ") {
		t.Errorf("a request without a name reads %q", row.Description)
	}
	other := request
	other.FileCount, other.TotalBytes = 1, 1<<20
	other.Name(request.Files)
	if got := inboxFilesSummary(other); got != "1 file, "+transferSize(1<<20)+" declared, but the file list differs" {
		t.Errorf("a list that is not what was declared reads %q", got)
	}
	script, command := teamsScript(t, &covR2HomeCAPI{}, menuStep{pick: "details"}, menuStep{pick: "approve"})
	if err := answerInboxRequest(command, nil, request); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"inbox", "approve", "req_1", "--generation", "4"}}; !reflect.DeepEqual(script.runs, want) || len(script.shown) != 1 {
		t.Errorf("ran %v, showed %v", script.runs, script.shown)
	}
}
