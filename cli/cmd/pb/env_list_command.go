package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/spf13/cobra"
)

// environmentVariableEntry is one value: a name and the place it is set for. Used is false when a closer place sets
// the same name, which only one machine's own list can tell.
type environmentVariableEntry struct {
	Name        string `json:"name"`
	SetFor      string `json:"set_for"` // team, all or machine
	MachineID   string `json:"machine_id,omitempty"`
	MachineName string `json:"machine,omitempty"`
	Used        *bool  `json:"used,omitempty"`
	label       string
	rank        int
}

// environmentPrecedence is the one rule for a name set in several places, as envinject merges the layers.
const environmentPrecedence = "The closest value wins: one machine, then all your machines, then the team."

// setForLabel names a place in the words the console uses.
func (t vaultScopeTarget) setForLabel(machineName string) (string, string, int) {
	switch {
	case t.kind == "team":
		return "team", "team " + t.owner, 0
	case t.machine == "":
		return "all", "all your machines", 1
	default:
		return "machine", firstNonEmpty(machineName, t.machine) + " only", 2
	}
}

func listEnvironmentVariables(command *cobra.Command, team, requestedMachine string, jsonOutput bool) error {
	if err := validateVaultScopeFlags(team, requestedMachine); err != nil {
		return err
	}
	client, err := envDependenciesOf(command.Context()).backendForCommand(command)
	if err != nil {
		return err
	}
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	target, err := vaultScopeTargetForCommand(command, client, manager.AccountID, team, requestedMachine)
	if err != nil {
		return err
	}
	workspace, err := effectiveWorkspace(command)
	if err != nil {
		return err
	}
	ctx := command.Context()
	fail := func(err error) error { return withNamesHint(safeEnvironmentVariableCommandError(ctx, err)) }
	places, err := environmentVariablePlaces(ctx, manager, workspace, target)
	if err != nil {
		return fail(err)
	}
	names := map[string]string{target.machine: target.machineName}
	for _, place := range places {
		if place.machine != "" && names[place.machine] == "" {
			if names, err = environmentMachineNames(ctx, client); err != nil {
				return friendlyCommandError(err)
			}
			break
		}
	}
	entries := []environmentVariableEntry{}
	for _, place := range places {
		if place.kind == "team" && team == "" {
			readable, note, err := teamVariablesReadable(ctx, manager, place.owner)
			if err != nil {
				return fail(err)
			}
			if !readable {
				if note != "" {
					fmt.Fprintln(command.ErrOrStderr(), note)
				}
				continue
			}
		}
		listed, err := manager.ListScopeNames(ctx, place.kind, place.owner, place.machine)
		if team == "" && errors.Is(err, environmentmanager.ErrVaultTeamGrantRequired) {
			fmt.Fprintln(command.ErrOrStderr(), "Variables for team "+place.owner+" are not shown: run pb env unlock to accept the team's key.")
			continue
		}
		if err != nil {
			return fail(err)
		}
		setFor, label, rank := place.setForLabel(names[place.machine])
		for _, name := range listed {
			entries = append(entries, environmentVariableEntry{Name: name, SetFor: setFor, MachineID: place.machine, MachineName: names[place.machine], label: label, rank: rank})
		}
	}
	defer deliverENVForService(ctx, manager)
	sortEnvironmentVariables(entries, target.machine != "")
	if jsonOutput {
		metadata, err := readVaultScopeMetadata(ctx, manager, target)
		if err != nil {
			return fail(err)
		}
		return writeVaultScopeMetadataJSON(command.OutOrStdout(), metadata, entries)
	}
	return writeEnvironmentVariables(command.OutOrStdout(), entries, target, team)
}

// environmentVariablePlaces is every place whose values the list shows: the team's own with --team, what reaches one
// machine with --machine, and otherwise everything this account may set in the workspace.
func environmentVariablePlaces(ctx context.Context, manager environmentmanager.PasswordVault, workspace string, target vaultScopeTarget) ([]vaultScopeTarget, error) {
	if target.kind == "team" {
		return []vaultScopeTarget{target}, nil
	}
	places := []vaultScopeTarget{}
	if workspace != "personal" {
		places = append(places, vaultScopeTarget{kind: "team", owner: workspace})
	}
	places = append(places, vaultScopeTarget{kind: "personal", owner: manager.AccountID})
	if target.machine != "" {
		return append(places, target), nil
	}
	client, ok := manager.Client.(interface {
		GetVaultPersonalScopes(context.Context) (api.VaultPersonalScopes, error)
	})
	if !ok {
		return nil, environmentmanager.ErrIntegrity
	}
	inventory, err := client.GetVaultPersonalScopes(ctx)
	if err != nil {
		return nil, err
	}
	for _, scope := range inventory.Scopes {
		if scope.WorkspaceID == workspace && scope.MachineID != "" {
			places = append(places, vaultScopeTarget{kind: "personal", owner: manager.AccountID, machine: scope.MachineID})
		}
	}
	return places, nil
}

func environmentMachineNames(ctx context.Context, client *api.Client) (map[string]string, error) {
	personal := *client
	if err := personal.SetWorkspace("personal"); err != nil {
		return nil, err
	}
	machines, err := personal.ListUserMachines(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(machines))
	for _, machine := range machines {
		names[machine.ID] = machine.Alias
	}
	return names, nil
}

// teamVariablesReadable says whether this account can open the team's variables, and if not what to do about it. A
// team without any has nothing to say.
func teamVariablesReadable(ctx context.Context, manager environmentmanager.PasswordVault, team string) (bool, string, error) {
	client, ok := manager.Client.(environmentmanager.VaultDataClient)
	if !ok {
		return false, "", environmentmanager.ErrIntegrity
	}
	state, err := client.GetVaultTeam(ctx, team)
	if api.IsNotFound(err) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	for _, member := range state.Members {
		if member.AccountID == manager.AccountID && member.Active && member.EnvPermission != "" {
			if member.GrantEpoch == state.KeyEpoch {
				return true, "", nil
			}
			return false, "Variables for team " + team + " are not shown: you don't have the team's current key. Ask an owner or admin to run pb env team grant " + team + " " + manager.AccountID + ", then run pb env unlock.", nil
		}
	}
	return false, "Variables for team " + team + " are not shown: your access doesn't include them.", nil
}

// sortEnvironmentVariables orders by name, then place. One machine's list puts the value it uses first and marks it.
func sortEnvironmentVariables(entries []environmentVariableEntry, oneMachine bool) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.rank != b.rank {
			return (a.rank > b.rank) == oneMachine
		}
		return a.label < b.label
	})
	if !oneMachine {
		return
	}
	for i := range entries {
		used := i == 0 || entries[i-1].Name != entries[i].Name
		entries[i].Used = &used
	}
}

func writeEnvironmentVariables(output io.Writer, entries []environmentVariableEntry, target vaultScopeTarget, team string) error {
	if len(entries) == 0 {
		where, flag := "", ""
		switch {
		case team != "":
			where, flag = " for team "+team, " --team"
		case target.machine != "":
			where = " for " + firstNonEmpty(target.machineName, target.machine)
		}
		_, err := fmt.Fprintf(output, "No variables%s yet. Set one with pb env set <name>%s, or a whole file with pb env import .env%s.\n", where, flag, flag)
		return err
	}
	writer := tabwriter.NewWriter(output, 0, 4, 3, ' ', 0)
	heading := "SET FOR"
	if target.machine != "" {
		heading = "VALUE USED"
	}
	fmt.Fprintf(writer, "NAME\t%s\n", heading)
	repeated := false
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		label := entry.label
		if target.machine != "" {
			replaced := []string{}
			for i+1 < len(entries) && entries[i+1].Name == entry.Name {
				i++
				replaced = append(replaced, entries[i].label)
			}
			if len(replaced) > 0 {
				label += " (replaces " + strings.Join(replaced, ", ") + ")"
			}
		}
		repeated = repeated || i > 0 && entries[i-1].Name == entry.Name
		fmt.Fprintf(writer, "%s\t%s\n", entry.Name, label)
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	if target.machine == "" && repeated {
		_, err := fmt.Fprintln(output, "\n"+environmentPrecedence)
		return err
	}
	return nil
}

// teamFlag reads --team: the active workspace, which must be a team.
func teamFlag(command *cobra.Command) (string, error) {
	on, _ := command.Flags().GetBool("team")
	if !on {
		return "", nil
	}
	workspace, err := effectiveWorkspace(command)
	if err != nil {
		return "", err
	}
	if workspace == "personal" {
		return "", localArgumentError("--team needs a team workspace: add --workspace <team>, or run pb switch <team> first")
	}
	return workspace, nil
}

// addPlaceFlags adds the flags that say who a value is for; without one it is for all your machines.
func addPlaceFlags(command *cobra.Command, vault string) {
	command.Flags().Bool("team", false, "everyone in the active team workspace")
	command.Flags().String("machine", "", "one of your machines only")
	if vault != "" {
		command.Flags().String("vault", "", vault)
	}
}

// placeFlags reads addPlaceFlags; at most one may be given.
func placeFlags(command *cobra.Command) (team, machine, vault string, err error) {
	if team, err = teamFlag(command); err != nil {
		return
	}
	machine, _ = command.Flags().GetString("machine")
	if command.Flags().Lookup("vault") != nil {
		vault, _ = command.Flags().GetString("vault")
	}
	if vault != "" && (team != "" || machine != "") {
		err = localArgumentError("--vault cannot be combined with --team or --machine")
	} else if team != "" && machine != "" {
		err = localArgumentError("--team cannot be combined with --machine")
	}
	return
}
