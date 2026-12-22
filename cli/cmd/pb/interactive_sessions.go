package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/spf13/cobra"
)

func actionHomeSessionActions(command *cobra.Command, target environmentTarget, session api.TerminalSession) error {
	for {
		actions := homeSessionActions(session)
		action, only, actionErr := pickIn(command, selector.Options{Title: session.Name, Items: actions})
		if errors.Is(actionErr, selector.ErrCanceled) {
			return nil
		}
		if actionErr != nil {
			return actionErr
		}
		if action.ID == "sharing" {
			if err := actionHomeSessionSharing(command, session.ID); !interactiveCanceled(err) {
				return err
			}
			continue
		}
		if action.ID == "attach" {
			if attachErr := executeInteractiveCommand(command, []string{"session", "attach", target.id, session.ID}); attachErr != nil {
				return attachErr
			}
			return nil
		}
		if action.ID == "rename" {
			name, promptErr := prompt.Text(prompt.TextOptions{Title: "Rename session", Description: target.name + "  ·  " + session.Name, Placeholder: session.Name, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
				if strings.TrimSpace(value) == "" {
					return errors.New("session name is required")
				}
				return nil
			}})
			if errors.Is(promptErr, prompt.ErrCanceled) && !only {
				continue
			}
			if promptErr != nil {
				return promptErr
			}
			if mutationErr := runHomeResult(command, []string{"session", "rename", target.id, session.ID, name}); mutationErr != nil {
				return mutationErr
			}
			return nil
		}
		if mutationErr := runHomeResult(command, []string{"session", action.ID, target.id, session.ID}); mutationErr != nil {
			return mutationErr
		}
		return nil
	}
}

// sharedSessionMenu is one session a teammate shares.
func sharedSessionMenu(command *cobra.Command, id, name string) error {
	action, err := chooseHomeAction(command, name, []selector.Item{{ID: "join", Title: "Join", Description: terminalSharingNotice}, {ID: "sharing", Title: "Who has access"}})
	if err != nil {
		return err
	}
	if action.ID == "sharing" {
		return actionHomeSessionSharing(command, id)
	}
	return executeInteractiveCommand(command, []string{"session", "join", id})
}

func actionHomeSessionSharing(command *cobra.Command, sessionID string) error {
	client, err := backendForCommand(command)
	if err != nil {
		return err
	}
	for {
		state, err := homeLoad(command, "Sharing", "Loading sharing", func(ctx context.Context) (api.SharedTerminalSession, error) {
			return client.TerminalSharing(ctx, sessionID)
		})
		if err != nil {
			return err
		}
		items := []selector.Item{{ID: "participants", Title: "Who has access", Description: "And who is connected now"}}
		if state.CanManage {
			items = append(items, selector.Item{ID: "share", Title: "Share with teammates", Description: terminalSharingNotice})
			if slices.ContainsFunc(state.Sharing.Grants, func(grant api.TerminalSharingGrant) bool { return grant.Active }) {
				items = append(items, selector.Item{ID: "remove", Title: "Remove someone"})
			}
			if state.Sharing.TeamID != "" {
				items = append(items, selector.Item{ID: "unshare", Title: "End sharing", Description: "Everyone else loses access"})
			}
		}
		action, only, err := pickIn(command, selector.Options{Title: state.Name, Items: items})
		if err != nil {
			return err
		}
		args := []string{"session", action.ID, sessionID}
		switch action.ID {
		case "share":
			choice, err := chooseTerminalAudience(command, client)
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			args = append(args, choice...)
		case "remove":
			account, err := chooseTerminalGrant(command, client, state)
			if interactiveCanceled(err) {
				continue
			}
			if err != nil {
				return err
			}
			args = append(args, account)
		}
		if err := runHomeResult(command, args); err != nil || only {
			return err
		}
	}
}

// chooseTerminalAudience asks who may join a terminal and what they may do, and returns the flags for pb session share.
func chooseTerminalAudience(command *cobra.Command, client *api.Client) ([]string, error) {
	teams, err := homeLoad(command, "Share with teammates", "Loading teams", client.ListTeams)
	if err != nil {
		return nil, err
	}
	workspace := client.Workspace()
	teams = slices.DeleteFunc(teams, func(team api.Team) bool {
		return workspace != "" && workspace != "personal" && workspace != team.TeamID
	})
	if len(teams) == 0 {
		return nil, errors.New("you are not in a team yet, so there is nobody to share with; create one with `pb team create`")
	}
	teamID := teams[0].TeamID
	if len(teams) > 1 {
		choices := make([]selector.Item, 0, len(teams))
		for _, team := range teams {
			choices = append(choices, selector.Item{ID: team.TeamID, Title: firstNonEmpty(team.Name, team.TeamID)})
		}
		choice, err := chooseHomeAction(command, "Which team?", choices)
		if err != nil {
			return nil, err
		}
		teamID = choice.ID
	}
	people, err := teamPeople(command, client, teamID)
	if err != nil {
		return nil, err
	}
	audience, err := chooseHomeAction(command, "Who can join?", append([]selector.Item{{ID: "all", Title: "Everyone in the team"}}, people...))
	if err != nil {
		return nil, err
	}
	role, err := chooseHomeActionIn(command, "What can they do?", terminalSharingNotice, []selector.Item{
		{ID: "viewer", Title: "Watch", Description: "See the terminal, type nothing"},
		{ID: "interactive", Title: "Type too", Description: "Run commands as you"},
	})
	if err != nil {
		return nil, err
	}
	args := []string{"--team", teamID, "--role", role.ID}
	if audience.ID == "all" {
		return append(args, "--all"), nil
	}
	return append(args, "--member", audience.ID), nil
}

// chooseTerminalGrant picks one of the people a terminal is shared with.
func chooseTerminalGrant(command *cobra.Command, client *api.Client, state api.SharedTerminalSession) (string, error) {
	people, err := teamPeople(command, client, state.Sharing.TeamID)
	if err != nil {
		return "", err
	}
	people = slices.DeleteFunc(people, func(person selector.Item) bool {
		return !slices.ContainsFunc(state.Sharing.Grants, func(grant api.TerminalSharingGrant) bool { return grant.Active && grant.AccountID == person.ID })
	})
	choice, only, err := pickIn(command, selector.Options{Title: "Remove who?", Items: people, Empty: "The people it is shared with left the team. End sharing instead.", Select: "remove"})
	if only {
		err = confirmHomeAction(command, "Remove "+choice.Title+"?", "They can no longer join this terminal.")
	}
	return choice.ID, err
}

// teamPeople lists a team's members by name; the server sends them only with the team's details.
func teamPeople(command *cobra.Command, client *api.Client, teamID string) ([]selector.Item, error) {
	team, err := homeLoad(command, "Teammates", "Loading members", func(ctx context.Context) (api.Team, error) { return client.GetTeamDetails(ctx, teamID) })
	if err != nil {
		return nil, err
	}
	var people []selector.Item
	for _, member := range team.Members {
		if member.Active {
			name := firstNonEmpty(member.DisplayName, member.Email, member.AccountID)
			detail := member.Email
			if detail == name {
				detail = ""
			}
			people = append(people, selector.Item{ID: member.AccountID, Title: name, Description: detail, Search: member.AccountID})
		}
	}
	return people, nil
}

func homeSessionActions(session api.TerminalSession) []selector.Item {
	actions := []selector.Item{}
	if session.State != "closed" {
		actions = append(actions, selector.Item{ID: "attach", Title: "Attach", Description: "Reopen this session"}, selector.Item{ID: "sharing", Title: "Share…", Description: "Give teammates access or see who has it"})
	}
	actions = append(actions, selector.Item{ID: "rename", Title: "Rename", Description: "Change the name shown in lists"})
	if session.State != "closed" {
		actions = append(actions, selector.Item{ID: "close", Title: "Close", Description: "End its process and clear recent output"})
	} else if !session.IsDefault {
		actions = append(actions, selector.Item{ID: "delete", Title: "Delete record", Description: "Remove this closed session from lists"})
	}
	return actions
}
