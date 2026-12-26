package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

func actionHomeTeams(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	return listScreen[teamRows]{
		id: "teams", title: "Teams", detail: "Loading teams", pick: true,
		load: func(ctx context.Context) (rows teamRows, err error) {
			var wait sync.WaitGroup
			var teamsErr, invitationsErr error
			wait.Go(func() { rows.teams, teamsErr = client.ListTeams(ctx) })
			wait.Go(func() { rows.received, invitationsErr = client.TeamInvitations(ctx, "") })
			wait.Wait()
			return rows, errors.Join(teamsErr, invitationsErr)
		},
		menu: func(rows teamRows) selector.Options {
			return selector.Options{Title: "Teams", Items: teamHomeItems(rows.teams, len(rows.received)), Empty: "You are not in a team yet. Create one with pb team create NAME."}
		},
		act: func(rows teamRows, selection selector.Result) error {
			if selection.Item.ID == "invitations" {
				return actionHomeInvitations(command)
			}
			return actionHomeTeam(command, rows.teams[slices.IndexFunc(rows.teams, func(team api.Team) bool { return team.TeamID == selection.Item.ID })])
		},
	}.run(command)
}

// teamRows is what the teams screen lists.
type teamRows struct {
	teams    []api.Team
	received []api.TeamInvitation
}

// chooseIn runs one menu on the command's terminal and returns the chosen row.
func chooseIn(command *cobra.Command, options selector.Options) (selector.Item, error) {
	options.Context, options.Stdin, options.Output = command.Context(), os.Stdin, command.ErrOrStderr()
	result, err := homeDependenciesOf(command.Context()).menu(options)
	return result.Item, err
}

// teamHomeItems lists received invitations first, since they wait for an answer, then your teams.
func teamHomeItems(teams []api.Team, invitations int) []selector.Item {
	items := make([]selector.Item, 0, len(teams)+1)
	if invitations > 0 {
		items = append(items, selector.Item{ID: "invitations", Title: fmt.Sprintf("Invitations (%d)", invitations), Description: "Teams that invited you", Action: true})
	}
	for _, team := range teams {
		detail := fmt.Sprintf("%s · %d member%s", firstNonEmpty(team.MyRole, "member"), team.MemberCount, plural(team.MemberCount))
		if team.Suspended {
			detail += " · suspended"
		}
		items = append(items, selector.Item{ID: team.TeamID, Title: firstNonEmpty(team.Name, team.TeamID), Description: detail})
	}
	return items
}

func actionHomeTeam(command *cobra.Command, team api.Team) error {
	teamID, name := team.TeamID, firstNonEmpty(team.Name, team.TeamID)
	for {
		action, err := chooseHomeAction(command, name, []selector.Item{
			{ID: "members", Title: "Members", Description: "Who is in the team; invite, change roles or remove"},
			{ID: "access", Title: "Machines and permissions", Description: "What the team shares and who may use it"},
			{ID: "leave", Title: "Leave team", Description: "Remove yourself from this team"},
		})
		if err != nil {
			return err
		}
		switch action.ID {
		case "members":
			err = actionHomeMembers(command, team)
		case "access":
			err = runHomeResult(command, []string{"team", "get", teamID})
		case "leave":
			if err = confirmThenRun(command, "Leave "+name+"?", "Your access to its machines and shared links ends now.", []string{"team", "leave", teamID}); err == nil {
				return nil
			}
		}
		if errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

// memberRows is what the members screen lists.
type memberRows struct {
	members []api.TeamMember
	invited []api.TeamInvitation // not answered yet; only owners and admins see them
}

const invitedPrefix = "invited:"

// actionHomeMembers lists a team's members and who is invited; owners and admins invite, change a role or remove
// someone from there.
func actionHomeMembers(command *cobra.Command, team api.Team) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	name := firstNonEmpty(team.Name, team.TeamID)
	manages := team.MyRole == "owner" || team.MyRole == "admin"
	return listScreen[memberRows]{
		id: "members/" + team.TeamID, title: name + " members", detail: "Loading members",
		load: func(ctx context.Context) (rows memberRows, err error) {
			var wait sync.WaitGroup
			var invitedErr error
			if manages {
				wait.Go(func() { rows.invited, invitedErr = client.TeamInvitations(ctx, team.TeamID) })
			}
			rows.members, err = client.ListTeamMembers(ctx, team.TeamID)
			wait.Wait()
			return rows, errors.Join(err, invitedErr)
		},
		menu: func(rows memberRows) selector.Options {
			items := memberItems(rows.members)
			if manages {
				for index := range items {
					items[index].Group = "Members"
				}
				for _, item := range invitationItems(rows.invited, true) {
					item.ID, item.Group = invitedPrefix+item.ID, "Invited"
					items = append(items, item)
				}
				items = append(items, selector.Item{ID: "invite", Group: "Invited", Title: "+ Invite someone", Description: "By email", Search: "add new", Action: true})
			}
			return selector.Options{Title: name + " members", Items: items}
		},
		act: func(rows memberRows, selection selector.Result) error {
			if !manages {
				selector.SetNotice("Only an owner or admin can change members.")
				return selector.ErrCanceled
			}
			if selection.Item.ID == "invite" {
				email, err := homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: "Invite to " + name, Description: "Email address", Placeholder: "name@example.test", Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()}) // pb team invite validates it
				if err != nil {
					return err
				}
				return runHomeResult(command, []string{"team", "invite", team.TeamID, strings.TrimSpace(email)})
			}
			if id, invited := strings.CutPrefix(selection.Item.ID, invitedPrefix); invited {
				return confirmThenRun(command, "Cancel the invitation?", selection.Item.Title+" can no longer use it to join "+name+".", []string{"team", "cancel-invite", team.TeamID, id})
			}
			return memberMenu(command, team, selection.Item)
		},
	}.run(command)
}

// confirmThenRun asks first, then runs the command and shows its result.
func confirmThenRun(command *cobra.Command, title, description string, args []string) error {
	if err := confirmHomeAction(command, title, description); err != nil {
		return err
	}
	return runHomeResult(command, args)
}

// memberItems names people, not account IDs.
func memberItems(members []api.TeamMember) []selector.Item {
	var items []selector.Item
	for _, member := range members {
		if !member.Active {
			continue
		}
		title := firstNonEmpty(member.DisplayName, member.Email, member.AccountID)
		detail := member.Role
		if member.Email != "" && member.Email != title {
			detail += " · " + member.Email
		}
		items = append(items, selector.Item{ID: member.AccountID, Title: title, Description: detail, Search: member.AccountID})
	}
	return items
}

func memberMenu(command *cobra.Command, team api.Team, member selector.Item) error {
	action, err := chooseHomeActionIn(command, member.Title, member.Description, []selector.Item{
		{ID: "admin", Title: "Make admin", Description: "Manages members and permissions"},
		{ID: "billing", Title: "Make billing admin", Description: "Manages seats and payment"},
		{ID: "auditor", Title: "Make auditor", Description: "Reads the activity log"},
		{ID: "member", Title: "Make member", Description: "Uses what the team shares"},
		{ID: "remove", Title: "Remove from team", Description: "Ends their team access now"},
	})
	if err != nil {
		return err
	}
	if action.ID == "remove" {
		kept, err := keysKept(command, team.TeamID)
		if err != nil {
			return err
		}
		return confirmThenRun(command, "Remove "+member.Title+"?", "Their team access ends now. Files and variables they already received stay with them."+kept, []string{"team", "remove", team.TeamID, member.ID})
	}
	return runHomeResult(command, []string{"team", "role", team.TeamID, member.ID, action.ID})
}

// keysKept says which repository keys stay on a removed member's computer: GitHub ends them only when they are deleted there.
func keysKept(command *cobra.Command, team string) (string, error) {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return "", err
	}
	repositories, err := client.TeamRepositories(command.Context(), team)
	if err != nil {
		return "", err
	}
	var names []string
	for _, repository := range repositories {
		if repository.AccessToken {
			names = append(names, repository.DisplayName)
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	return " Their computer has the key to " + strings.Join(names, ", ") + ". You can replace it on GitHub.", nil
}

func invitationItems(invitations []api.TeamInvitation, sent bool) []selector.Item {
	items := []selector.Item{}
	for _, item := range invitations {
		row := selector.Item{ID: item.InvitationID, Title: item.TeamID, Description: "expires " + relativeTimestamp(item.ExpiresAt)}
		if sent {
			row.Title = teamInvitationRecipient(item)
		} else if from := firstNonEmpty(item.CreatedByEmail, item.DisplayName); from != "" {
			row.Description = "from " + from + " · " + row.Description
		}
		items = append(items, row)
	}
	return items
}

// actionHomeInvitations lists the invitations this account received.
func actionHomeInvitations(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	return listScreen[[]api.TeamInvitation]{
		id: "invitations", title: "Invitations", detail: "Loading invitations", pick: true,
		load: func(ctx context.Context) ([]api.TeamInvitation, error) { return client.TeamInvitations(ctx, "") },
		menu: func(invitations []api.TeamInvitation) selector.Options {
			return selector.Options{Title: "Invitations", Items: invitationItems(invitations, false), Empty: "No invitations are waiting for you."}
		},
		act: func(invitations []api.TeamInvitation, selection selector.Result) error {
			return answerInvitation(command, selection.Item)
		},
	}.run(command)
}

// answerInvitation accepts or declines one invitation; declining asks first.
func answerInvitation(command *cobra.Command, invitation selector.Item) error {
	action, err := chooseHomeActionIn(command, "Invitation to "+invitation.Title, invitation.Description, []selector.Item{
		{ID: "accept", Title: "Accept", Description: "Join this team"},
		{ID: "decline", Title: "Decline", Description: "They have to invite you again"},
	})
	if err != nil {
		return err
	}
	if action.ID == "decline" {
		return confirmThenRun(command, "Decline the invitation?", "To join "+invitation.Title+" later you need a new one.", []string{"team", "decline", invitation.ID})
	}
	return runHomeResult(command, []string{"team", "accept", invitation.ID})
}
