package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/shared/envname"
	"github.com/spf13/cobra"
)

func runEnvironmentVariablesTUI(command *cobra.Command) error {
	client, err := envDependenciesOf(command.Context()).backendForCommand(command)
	if err != nil {
		return err
	}
	endScreen := selector.BeginScreen(command.ErrOrStderr())
	defer endScreen()
	personal := *client
	if err := personal.SetWorkspace("personal"); err != nil {
		return err
	}
	machines, err := homeLoad(command, "Environment variables", "Loading machines", func(ctx context.Context) ([]api.UserMachine, error) { return personal.ListUserMachines(ctx) })
	if err != nil {
		return friendlyCommandError(err)
	}
	workspace, err := effectiveWorkspace(command)
	if err != nil {
		return err
	}
	items := environmentVariableScopePickerItemsFor(machines, workspace)
	for {
		selection, selectErr := chooseIn(command, selector.Options{Title: "Environment variables", Subtitle: "Which machines get them?", Items: items})
		if selectErr != nil {
			return selectErr
		}
		target := environmentVariableTarget{}
		if selection.ID == "team-global" {
			target.teamID = workspace
		} else if selection.ID != "workspace" {
			for _, machine := range machines {
				if machine.ID == selection.ID {
					target = environmentVariableTarget{machineID: machine.ID, machineName: machine.Alias}
					break
				}
			}
		}
		if err := runEnvironmentVariableScopeTUI(command, client, target); err != nil && !interactiveCanceled(err) {
			if errors.Is(err, selector.ErrInterrupted) {
				return err
			}
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func environmentVariableScopePickerItemsFor(machines []api.UserMachine, workspace string) []selector.Item {
	name, description, search := "All my machines", "Encrypted; automatic delivery to every machine you sign in on", "account personal global encrypted"
	if workspace != "personal" {
		name, description, search = "My own, in team "+workspace, "Private to you; they win over the team's on your machines", workspace+" member private global encrypted"
	}
	items := []selector.Item{{ID: "workspace", Title: name, Description: description, Search: search}}
	deviceDescription := "Only this machine"
	if workspace != "personal" {
		items = append([]selector.Item{{ID: "team-global", Title: "Team " + workspace, Description: "Shared with the team's machines", Search: workspace + " shared team global encrypted"}}, items...)
		deviceDescription = "Only this machine, private in Team " + workspace
	}
	for _, machine := range environmentVariableMachines(machines) {
		items = append(items, selector.Item{ID: machine.ID, Title: machine.Alias, Description: machineAvailabilityLabel(machine) + " · " + strings.ToLower(deviceDescription[:1]) + deviceDescription[1:], Search: machine.ID + " " + machine.Alias + " personal override"})
	}
	return items
}

// environmentVariableScopeActions lists the names; Enter changes a value, so removing one is a key, not the row.
func environmentVariableScopeActions(metadata vaultScopeMetadata, canEdit bool) []selector.Item {
	var items []selector.Item
	for _, name := range metadata.Names {
		items = append(items, selector.Item{ID: "name:" + name, Title: name, Description: "value hidden"})
	}
	if canEdit {
		items = append(items, selector.Item{ID: "set", Title: "Add a variable", Description: "Or type its name here", Action: true})
	}
	return items
}

// typedVariableRows offers the typed text as a new variable when it can be a name that is not listed yet.
func typedVariableRows(names []string) func(string) []selector.Item {
	return func(value string) []selector.Item {
		if envname.Check(value) != nil || slices.Contains(names, value) {
			return nil
		}
		return []selector.Item{{ID: "new:" + value, Title: "Add " + value, Description: "Its value is typed hidden", Action: true}}
	}
}

func environmentVariablePickerScope(workspace, account string, target environmentVariableTarget) (vaultScopeTarget, error) {
	if target.teamID != "" {
		if workspace == "personal" || target.teamID != workspace || target.machineID != "" {
			return vaultScopeTarget{}, errors.New("these shared variables belong to another workspace; switch to it first")
		}
		return vaultScopeTarget{kind: "team", owner: workspace, label: "team " + workspace + " (shared)"}, nil
	}
	label := "all my machines"
	if workspace != "personal" {
		label = "my machines, private in team " + workspace
	}
	if target.machineID != "" {
		label = firstNonEmpty(target.machineName, target.machineID) + " only"
	}
	return vaultScopeTarget{kind: "personal", owner: account, machine: target.machineID, label: label}, nil
}

// runEnvironmentVariableScopeTUI lists one scope's variables: Enter changes one, Ctrl+D removes it, typing a new name
// adds it.
func runEnvironmentVariableScopeTUI(command *cobra.Command, client *api.Client, target environmentVariableTarget) error {
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	workspace, err := effectiveWorkspace(command)
	if err != nil {
		return err
	}
	scope, err := environmentVariablePickerScope(workspace, manager.AccountID, target)
	if err != nil {
		return err
	}
	canEdit := true
	if scope.kind == "team" {
		if canEdit, err = openTeamVariables(command, client, manager, scope); err != nil {
			return err
		}
	}
	for {
		metadata, err := homeLoad(command, "Environment variables", "Loading names", func(ctx context.Context) (vaultScopeMetadata, error) {
			return readVaultScopeMetadata(ctx, manager, scope)
		})
		if locked := envVaultLockedHere(err); locked {
			if err := openEnvVault(command); err != nil {
				return err
			}
			if manager, err = envDependenciesOf(command.Context()).passwordVault(command); err != nil {
				return safeEnvironmentVariableCommandError(command.Context(), err)
			}
			continue
		}
		if err != nil {
			return safeEnvironmentVariableCommandError(command.Context(), err)
		}
		options := selector.Options{Context: command.Context(), Stdin: os.Stdin, Output: command.ErrOrStderr(),
			Title: "Variables for " + scope.label, Subtitle: "Encrypted. New programs get them; values are never shown.",
			Items: environmentVariableScopeActions(metadata, canEdit), Empty: "No variables yet.", Select: "change value",
		}
		if canEdit {
			options.Keys = []selector.Key{{Key: "ctrl+d", Action: "remove", Desc: "remove"}}
			options.Typed = typedVariableRows(metadata.Names)
		} else {
			options.Subtitle = "You can see the names; only members with write access change them."
		}
		selection, err := homeDependenciesOf(command.Context()).menu(options)
		if err != nil {
			return err
		}
		if !canEdit {
			continue
		}
		if err = changeEnvironmentVariable(command, client, manager, scope, selection); err != nil && !interactiveCanceled(err) {
			if errors.Is(err, selector.ErrInterrupted) {
				return err
			}
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

// envVaultLockedHere says whether err only means that this computer has not opened the account's variables yet.
func envVaultLockedHere(err error) bool {
	return err != nil && onlyEnvironmentFailureLeaves(err, func(leaf error) bool {
		return leaf == config.ErrSecretNotFound || errors.Is(leaf, environmentmanager.ErrVaultLocked)
	})
}

// openEnvVault offers what makes the variables usable on this computer, instead of naming commands to run.
func openEnvVault(command *cobra.Command) error {
	choice, err := chooseHomeActionIn(command, "Environment variables", "They are encrypted and not open on this computer yet.", []selector.Item{
		{ID: "unlock", Title: "Unlock", Description: "I already have variables: enter my vault password"},
		{ID: "init", Title: "Set up", Description: "First time: choose a vault password"},
	})
	if err != nil {
		return err
	}
	return executeInteractiveCommand(command, []string{"env", choice.ID})
}

// openTeamVariables sets up a team's shared variables on first use and says whether this account may change them.
func openTeamVariables(command *cobra.Command, client *api.Client, manager environmentmanager.PasswordVault, scope vaultScopeTarget) (canEdit bool, err error) {
	data, ok := manager.Client.(environmentmanager.VaultDataClient)
	if !ok {
		return false, environmentmanager.ErrIntegrity
	}
	state, err := data.GetVaultTeam(command.Context(), scope.owner)
	if api.IsNotFound(err) {
		return true, createTeamVariables(command, client, manager, scope.owner)
	}
	if err != nil {
		return false, safeEnvironmentVariableCommandError(command.Context(), err)
	}
	for _, member := range state.Members {
		if member.AccountID == manager.AccountID && member.Active && member.EnvPermission == "write" {
			return true, nil
		}
	}
	return false, nil
}

func createTeamVariables(command *cobra.Command, client *api.Client, manager environmentmanager.PasswordVault, teamID string) error {
	team, err := client.GetTeamDetails(command.Context(), teamID)
	if err != nil {
		return friendlyCommandError(err)
	}
	membership, err := vaultTeamInitializationMembership(team, manager.AccountID)
	if err != nil {
		return err
	}
	if err := confirmHomeAction(command, "Start shared variables for "+teamID+"?", "The team's machines receive them. Your own variables stay private."); err != nil {
		return err
	}
	if err := manager.CreateTeamAt(command.Context(), teamID, team.Generation, membership); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	return refreshENVLayers(command, manager, true)
}

// changeEnvironmentVariable removes the selected variable, or asks for a value and saves it.
func changeEnvironmentVariable(command *cobra.Command, client *api.Client, manager environmentmanager.PasswordVault, scope vaultScopeTarget, selection selector.Result) error {
	kind, name, _ := strings.Cut(selection.Item.ID, ":")
	if selection.Action == "remove" {
		if kind != "name" {
			return nil
		}
		if err := confirmHomeAction(command, "Remove "+name+"?", "Programs that already run keep it."); err != nil {
			return err
		}
		if err := homeLoading(command, "Environment variables", "Removing "+name, func(ctx context.Context) error {
			return manager.RemoveScopeVariable(ctx, scope.kind, scope.owner, scope.machine, name)
		}); err != nil {
			return safeEnvironmentVariableCommandError(command.Context(), err)
		}
		if err := refreshENVRecordScope(command, manager, scope.kind, scope.owner, scope.machine); err != nil {
			return err
		}
		selector.SetNotice("Removed " + name + " from " + scope.label + ".")
		return nil
	}
	if kind == "set" {
		var err error
		if name, err = homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Context: command.Context(), Title: "Variable name", Description: "Letters, numbers and underscores", Placeholder: "NAME", Validate: envname.Check, Stdin: os.Stdin, Output: command.ErrOrStderr()}); err != nil {
			return err
		}
	}
	value, err := prompt.Secret(prompt.SecretOptions{Context: command.Context(), Title: "Value of " + name, Description: "Hidden while you type or paste", Stdin: os.Stdin, Output: command.ErrOrStderr(), MaxBytes: api.MaximumEnvironmentVariableValueBytes})
	if err != nil {
		return err
	}
	defer clear(value)
	if err := homeLoading(command, "Environment variables", "Encrypting and saving "+name, func(ctx context.Context) (err error) {
		if manager.WindowsNames, err = scopeReachesWindows(ctx, client, scope); err == nil {
			err = manager.SetScopeVariable(ctx, scope.kind, scope.owner, scope.machine, name, value)
		}
		return err
	}); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	if err := refreshENVRecordScope(command, manager, scope.kind, scope.owner, scope.machine); err != nil {
		return err
	}
	selector.SetNotice("Saved " + name + " for " + scope.label + ". Programs you start now get it.")
	return nil
}
