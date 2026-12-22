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
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

func actionHomeTeams(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	for {
		var teams []api.Team
		var received []api.TeamInvitation
		if err := homeLoading(command, "Teams", "Loading teams", func(ctx context.Context) error {
			var wait sync.WaitGroup
			var teamsErr, invitationsErr error
			wait.Go(func() { teams, teamsErr = client.ListTeams(ctx) })
			wait.Go(func() { received, invitationsErr = client.TeamInvitations(ctx, "") })
			wait.Wait()
			return errors.Join(teamsErr, invitationsErr)
		}); err != nil {
			return err
		}
		choice, err := chooseIn(command, selector.Options{Title: "Teams", Items: teamHomeItems(teams, len(received)), Empty: "You are not in a team yet. Create one with pb team create NAME."})
		if err != nil {
			return err
		}
		if choice.ID == "invitations" {
			err = actionHomeInvitations(command, "", false)
		} else {
			index := slices.IndexFunc(teams, func(team api.Team) bool { return team.TeamID == choice.ID })
			err = actionHomeTeam(command, teams[index])
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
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
			{ID: "members", Title: "Members", Description: "Who is in the team; change roles or remove"},
			{ID: "invite", Title: "Invite", Description: "Invite someone by email"},
			{ID: "sent", Title: "Sent invitations", Description: "Review or cancel invitations"},
			{ID: "access", Title: "Machines and permissions", Description: "What the team shares and who may use it"},
			{ID: "leave", Title: "Leave team", Description: "Remove yourself from this team"},
		})
		if err != nil {
			return err
		}
		switch action.ID {
		case "members":
			err = actionHomeMembers(command, team)
		case "invite":
			var email string
			email, err = homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: "Invite to " + name, Description: "Email address", Placeholder: "name@example.test", Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr()}) // pb team invite validates it
			if err == nil {
				err = runHomeResult(command, []string{"team", "invite", teamID, strings.TrimSpace(email)})
			}
		case "sent":
			err = actionHomeInvitations(command, teamID, true)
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

// actionHomeMembers lists a team's members; owners and admins change a role or remove someone from there.
func actionHomeMembers(command *cobra.Command, team api.Team) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	name := firstNonEmpty(team.Name, team.TeamID)
	manages := team.MyRole == "owner" || team.MyRole == "admin"
	for {
		members, err := homeLoad(command, "Members", "Loading members", func(ctx context.Context) ([]api.TeamMember, error) { return client.ListTeamMembers(ctx, team.TeamID) })
		if err != nil {
			return err
		}
		choice, err := chooseIn(command, selector.Options{Title: name + " members", Items: memberItems(members)})
		if err != nil {
			return err
		}
		if !manages {
			selector.SetNotice("Only an owner or admin can change members.")
			continue
		}
		if err := memberMenu(command, team, choice); err != nil && !interactiveCanceled(err) {
			if errors.Is(err, selector.ErrInterrupted) {
				return err
			}
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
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
		return confirmThenRun(command, "Remove "+member.Title+"?", "Their team access ends now. Files and variables they already received stay with them.", []string{"team", "remove", team.TeamID, member.ID})
	}
	return runHomeResult(command, []string{"team", "role", team.TeamID, member.ID, action.ID})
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

func actionHomeInvitations(command *cobra.Command, team string, sent bool) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	title, empty := "Invitations", "No invitations are waiting for you."
	if sent {
		title, empty = "Sent invitations", "No invitations are waiting for an answer."
	}
	for {
		invitations, err := homeLoad(command, title, "Loading invitations", func(ctx context.Context) ([]api.TeamInvitation, error) { return client.TeamInvitations(ctx, team) })
		if err != nil {
			return err
		}
		choice, err := chooseIn(command, selector.Options{Title: title, Items: invitationItems(invitations, sent), Empty: empty})
		if err != nil {
			return err
		}
		item := invitations[slices.IndexFunc(invitations, func(item api.TeamInvitation) bool { return item.InvitationID == choice.ID })]
		if err = answerInvitation(command, item, sent); errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

// answerInvitation accepts, declines or cancels one invitation; taking one away asks first.
func answerInvitation(command *cobra.Command, item api.TeamInvitation, sent bool) error {
	if sent {
		return confirmThenRun(command, "Cancel the invitation?", teamInvitationRecipient(item)+" can no longer use it to join "+item.TeamID+".", []string{"team", "cancel-invite", item.TeamID, item.InvitationID})
	}
	action, err := chooseHomeAction(command, "Invitation to "+item.TeamID, []selector.Item{
		{ID: "accept", Title: "Accept", Description: "Join this team"},
		{ID: "decline", Title: "Decline", Description: "They have to invite you again"},
	})
	if err != nil {
		return err
	}
	if action.ID == "decline" {
		return confirmThenRun(command, "Decline the invitation?", "To join "+item.TeamID+" later you need a new one.", []string{"team", "decline", item.InvitationID})
	}
	return runHomeResult(command, []string{"team", "accept", item.InvitationID})
}
