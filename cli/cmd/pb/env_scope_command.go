package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/spf13/cobra"
)

type vaultScopeTarget struct {
	kind    string
	owner   string
	machine string
	label   string // who the value is for, in a sentence: "all your machines"
	// machineName is the machine's name, when it is set for one.
	machineName string
}

type vaultScopeMetadata struct {
	OwnerKind  string
	OwnerID    string
	MachineID  string
	KeyEpoch   uint64
	Revision   uint64
	DocumentID string
	Names      []string
}

func addVaultScopeCommands(root *cobra.Command) {
	rotate := &cobra.Command{
		Use:   "rotate",
		Short: "Replace your encryption key; your variables stay",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			manager, err := envDependenciesOf(command.Context()).passwordVault(command)
			if err != nil {
				return err
			}
			if err := manager.RotatePersonal(command.Context()); err != nil {
				return safeEnvironmentVariableCommandError(command.Context(), err)
			}
			if err := refreshENVLayers(command, manager, true); err != nil {
				return err
			}
			return writeVaultMutationResult(command, map[string]any{"scope": "personal", "rotated": true}, "Replaced your encryption key. Your variables and password stay.")
		},
	}
	cancel := &cobra.Command{
		Use:   "cancel",
		Short: "Cancel an unfinished key replacement",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			manager, err := envDependenciesOf(command.Context()).passwordVault(command)
			if err != nil {
				return err
			}
			confirmation, _ := command.Flags().GetString("confirm")
			expected := "CANCEL ENV ROTATE " + manager.AccountID
			if confirmation != expected {
				return invocationError(errors.New("rotation cancel requires --confirm `CANCEL ENV ROTATE <account_id>`"))
			}
			if err := manager.AbortPersonalRotation(command.Context()); err != nil {
				return safeEnvironmentVariableCommandError(command.Context(), err)
			}
			return writeVaultMutationResult(command, map[string]any{"scope": "personal", "rotation_canceled": true}, "Canceled the unfinished key replacement.")
		},
	}
	cancel.Flags().String("confirm", "", "exact confirmation phrase: CANCEL ENV ROTATE <account_id>")
	rotate.Flags().Bool("json", false, "print JSON")
	cancel.Flags().Bool("json", false, "print JSON")
	rotate.AddCommand(cancel)
	root.AddCommand(rotate)

	team := &cobra.Command{
		Use:   "team",
		Short: "Share a team's variables: give members the key, replace it, start over",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 0 {
				return localArgumentError("unknown ENV team action; run `pb env team --help` to list supported actions")
			}
			return nil
		},
		RunE: func(command *cobra.Command, _ []string) error { return command.Help() },
	}
	create := &cobra.Command{
		Use:   "create <team>",
		Short: "Turn on shared variables for a team (its owner, once)",
		Args:  commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			return runVaultTeamCreate(command, args[0])
		},
	}
	grant := &cobra.Command{
		Use:   "grant <team> <account>",
		Short: "Give a member the team's key, so they can use its variables",
		Args:  commandArgs(cobra.ExactArgs(2)),
		RunE: func(command *cobra.Command, args []string) error {
			return runVaultTeamGrant(command, args[0], args[1])
		},
	}
	teamRotate := &cobra.Command{
		Use:   "rotate <team>",
		Short: "Replace the team's key; its variables stay",
		Args:  commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			return runVaultTeamRotate(command, args[0])
		},
	}
	teamRotate.Flags().String("confirm", "", "exact confirmation phrase: ROTATE ENV TEAM <team>")
	revoke := &cobra.Command{
		Use:   "revoke <team>",
		Short: "Replace the team's key and leave some members out",
		Args:  commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			remove, _ := command.Flags().GetStringArray("remove")
			totalLoss, _ := command.Flags().GetBool("total-loss")
			confirm, _ := command.Flags().GetString("confirm")
			return runVaultTeamRevoke(command, args[0], remove, totalLoss, confirm)
		},
	}
	revoke.Flags().StringArray("remove", nil, "account to remove; repeat for multiple accounts")
	revoke.Flags().Bool("total-loss", false, "discard the previous team values while rotating the team key")
	revoke.Flags().String("confirm", "", "exact confirmation phrase for this destructive rotation")
	reset := &cobra.Command{
		Use:   "reset <team>",
		Short: "Delete every team variable and start again with a new key",
		Args:  commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			teamID := args[0]
			confirmation, _ := command.Flags().GetString("confirm")
			if !vaultCommandIdentifier(teamID) || confirmation != "RESET ENV TEAM "+teamID {
				return invocationError(errors.New("team reset requires --confirm `RESET ENV TEAM <team>`"))
			}
			manager, err := envDependenciesOf(command.Context()).passwordVault(command)
			if err != nil {
				return err
			}
			if err := manager.RotateTeam(command.Context(), teamID, nil, true); err != nil {
				return safeEnvironmentVariableCommandError(command.Context(), err)
			}
			if err := refreshENVLayers(command, manager, true); err != nil {
				return err
			}
			return writeVaultMutationResult(command, map[string]any{"team": teamID, "reset": true}, fmt.Sprintf("Deleted every variable of team %s and made a new key.", teamID))
		},
	}
	reset.Flags().String("confirm", "", "exact confirmation phrase: RESET ENV TEAM <team>")
	for _, command := range []*cobra.Command{create, grant, teamRotate, revoke, reset} {
		command.Flags().Bool("json", false, "print JSON")
	}
	team.AddCommand(create, grant, teamRotate, revoke, reset)
	root.AddCommand(team)

	grants := &cobra.Command{Use: "grants", Short: "Accept team keys other members gave you", Args: commandArgs(cobra.NoArgs)}
	syncGrants := &cobra.Command{
		Use:   "sync",
		Short: "Accept team keys now (pb env unlock does it too)",
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			manager, err := envDependenciesOf(command.Context()).passwordVault(command)
			if err != nil {
				return err
			}
			if err := manager.SyncTeamGrants(command.Context()); err != nil {
				return safeEnvironmentVariableCommandError(command.Context(), err)
			}
			if err := refreshENVLayers(command, manager, true); err != nil {
				return err
			}
			return writeVaultMutationResult(command, map[string]any{"grants_synchronized": true}, "Team keys accepted.")
		},
	}
	syncGrants.Flags().Bool("json", false, "print JSON")
	grants.AddCommand(syncGrants)
	root.AddCommand(grants)

	host := &cobra.Command{Use: "host", Short: "Check whether a machine has received its variables", Args: commandArgs(cobra.NoArgs)}
	show := &cobra.Command{Use: "show", Short: "Show whether a machine has received its variables", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, _ []string) error {
		requested, _ := command.Flags().GetString("machine")
		return runVaultHostShow(command, requested)
	}}
	show.Flags().String("machine", "", "machine name or ID; defaults to this enrolled machine")
	show.Flags().Bool("json", false, "print host delivery metadata without ciphertext or keys")
	host.AddCommand(show)
	root.AddCommand(host)
}

func setEnvironmentVariableForScope(command *cobra.Command, team, requestedMachine, name string, valueStdin bool, valueFile string) error {
	if err := environmentVariableNameError(name); err != nil {
		return err
	}
	target, err := setEnvironmentVariables(command, team, requestedMachine, func() (map[string][]byte, error) {
		value, err := readEnvironmentVariableValueFile(command, valueStdin, valueFile)
		return map[string][]byte{name: value}, err
	})
	if err != nil || jsonOutputRequested(command) {
		return err
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "Set %s for %s.\n", name, target.label)
	return err
}

// setEnvironmentVariables sets the names read returns in one place, all or none, and says which place. The values are
// read (or asked for) once the place is known to exist, and cleared afterwards.
func setEnvironmentVariables(command *cobra.Command, team, requestedMachine string, read func() (map[string][]byte, error)) (vaultScopeTarget, error) {
	if err := validateVaultScopeFlags(team, requestedMachine); err != nil {
		return vaultScopeTarget{}, err
	}
	client, err := envDependenciesOf(command.Context()).backendForCommand(command)
	if err != nil {
		return vaultScopeTarget{}, err
	}
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return vaultScopeTarget{}, err
	}
	target, err := vaultScopeTargetForCommand(command, client, manager.AccountID, team, requestedMachine)
	if err != nil {
		return target, err
	}
	values, err := read()
	if err != nil {
		return target, err
	}
	defer func() {
		for _, value := range values {
			clear(value)
		}
	}()
	if manager.WindowsNames, err = scopeReachesWindows(command.Context(), client, target); err != nil {
		return target, err
	}
	if err := manager.SetScopeVariables(command.Context(), target.kind, target.owner, target.machine, values); err != nil {
		return target, safeEnvironmentVariableCommandError(command.Context(), err)
	}
	return target, refreshENVRecordScope(command, manager, target.kind, target.owner, target.machine)
}

func unsetEnvironmentVariableForScope(command *cobra.Command, team, requestedMachine, name string) error {
	if err := environmentVariableNameError(name); err != nil {
		return err
	}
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
	if err := confirmMutation(command, "env-unset:"+target.kind+":"+target.owner+":"+target.machine+":"+name, fmt.Sprintf("Remove %s set for %s? New commands and terminals stop getting this value.", name, target.label)); err != nil {
		return err
	}
	if err := manager.RemoveScopeVariable(command.Context(), target.kind, target.owner, target.machine, name); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	if err := refreshENVRecordScope(command, manager, target.kind, target.owner, target.machine); err != nil {
		return err
	}
	if jsonOutputRequested(command) {
		return nil
	}
	_, err = fmt.Fprintf(command.OutOrStdout(), "Unset %s for %s.\n", name, target.label)
	return err
}

func vaultScopeTargetForCommand(command *cobra.Command, client *api.Client, accountID, team, requestedMachine string) (vaultScopeTarget, error) {
	team = strings.TrimSpace(team)
	requestedMachine = strings.TrimSpace(requestedMachine)
	if err := validateVaultScopeFlags(team, requestedMachine); err != nil {
		return vaultScopeTarget{}, err
	}
	workspace, err := effectiveWorkspace(command)
	if err != nil {
		return vaultScopeTarget{}, err
	}
	if team != "" {
		if !vaultCommandIdentifier(team) {
			return vaultScopeTarget{}, invocationError(errors.New("team must be a valid account identifier"))
		}
		if workspace != team {
			return vaultScopeTarget{}, fmt.Errorf("team %q is not the active workspace; run `pb switch %s` or use `--workspace %s`", team, team, team)
		}
		return vaultScopeTarget{kind: "team", owner: team, label: "team " + team}, nil
	}
	if requestedMachine != "" {
		personal := *client
		if err := personal.SetWorkspace("personal"); err != nil {
			return vaultScopeTarget{}, err
		}
		target, err := environmentVariableTargetForCommand(command, &personal, requestedMachine)
		if err != nil {
			return vaultScopeTarget{}, err
		}
		machineLabel := firstNonEmpty(target.machineName, target.machineID) + " only"
		if workspace != "personal" {
			machineLabel += ", in team " + workspace
		}
		return vaultScopeTarget{kind: "personal", owner: accountID, machine: target.machineID, label: machineLabel, machineName: target.machineName}, nil
	}
	label := "all your machines"
	if workspace != "personal" {
		label += " in team " + workspace
	}
	return vaultScopeTarget{kind: "personal", owner: accountID, label: label}, nil
}

// scopeReachesWindows reports whether the scope is delivered to a Windows
// machine. Windows environment names ignore case, so such a scope may not hold
// two names that differ only by case. A device scope reaches that one machine;
// every other scope reaches each machine of its workspace that this account can
// list. The server only ever sees ciphertext, so this cannot be checked there.
func scopeReachesWindows(ctx context.Context, client *api.Client, target vaultScopeTarget) (bool, error) {
	machines, err := client.ListUserMachines(ctx)
	if err != nil {
		return false, friendlyCommandError(err)
	}
	if target.machine == "" {
		for _, machine := range machines {
			if strings.EqualFold(machine.Platform, "windows") {
				return true, nil
			}
		}
		return false, nil
	}
	for _, machine := range machines {
		if machine.ID == target.machine {
			return strings.EqualFold(machine.Platform, "windows"), nil
		}
	}
	personal := *client
	if err := personal.SetWorkspace("personal"); err != nil {
		return false, err
	}
	return scopeReachesWindows(ctx, &personal, target)
}

func validateVaultScopeFlags(team, requestedMachine string) error {
	if strings.TrimSpace(team) != "" && strings.TrimSpace(requestedMachine) != "" {
		return invocationError(errors.New("--team cannot be combined with --machine"))
	}
	return nil
}

func vaultCommandIdentifier(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for index, char := range value {
		if index == 0 && !((char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9')) {
			return false
		}
		if !((char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '_' || char == '-') {
			return false
		}
	}
	return true
}

func readVaultScopeMetadata(ctx context.Context, manager environmentmanager.PasswordVault, target vaultScopeTarget) (vaultScopeMetadata, error) {
	if ctx == nil {
		return vaultScopeMetadata{}, environmente2ee.ErrInvalid
	}
	data, ok := manager.Client.(environmentmanager.VaultDataClient)
	if !ok {
		return vaultScopeMetadata{}, environmente2ee.ErrInvalid
	}
	names, err := manager.ListScopeNames(ctx, target.kind, target.owner, target.machine)
	if err != nil {
		return vaultScopeMetadata{}, err
	}
	metadata := vaultScopeMetadata{OwnerKind: target.kind, OwnerID: target.owner, MachineID: target.machine, Names: names}
	state, err := data.GetVaultScope(ctx, target.kind, target.owner, target.machine)
	if api.IsNotFound(err) {
		return metadata, nil
	}
	if err != nil {
		return vaultScopeMetadata{}, err
	}
	scope, err := api.DecodeVaultScope(state)
	if err != nil || scope.Claims.Issuer != manager.Issuer || scope.Claims.OwnerKind != target.kind || scope.Claims.OwnerID != target.owner || scope.Claims.MachineID != target.machine {
		return vaultScopeMetadata{}, environmentmanager.ErrIntegrity
	}
	metadata.KeyEpoch = scope.Claims.KeyEpoch
	metadata.Revision = scope.Claims.Revision
	metadata.DocumentID = scope.ID.String()
	sort.Strings(metadata.Names)
	return metadata, nil
}

// writeVaultScopeMetadataJSON is `pb env list --json`: names, key_epoch and revision are the selected place's own;
// variables is the list the text form shows.
func writeVaultScopeMetadataJSON(output io.Writer, metadata vaultScopeMetadata, variables []environmentVariableEntry) error {
	return json.NewEncoder(output).Encode(map[string]any{
		"schema_version": "1.0",
		"ok":             true,
		"data": struct {
			OwnerKind  string   `json:"owner_kind"`
			OwnerID    string   `json:"owner_id"`
			MachineID  string   `json:"machine_id,omitempty"`
			KeyEpoch   uint64   `json:"key_epoch"`
			Revision   uint64   `json:"revision"`
			DocumentID string   `json:"document_id,omitempty"`
			Names      []string `json:"names"`

			Variables []environmentVariableEntry `json:"variables"`
		}{metadata.OwnerKind, metadata.OwnerID, metadata.MachineID, metadata.KeyEpoch, metadata.Revision, metadata.DocumentID, metadata.Names, variables},
	})
}

func writeVaultMutationResult(command *cobra.Command, data any, message string) error {
	if jsonOutputRequested(command) {
		return writeCLIJSON(command.OutOrStdout(), data)
	}
	_, err := fmt.Fprintln(command.OutOrStdout(), message)
	return err
}

func vaultTeamInitializationMembership(team api.Team, account string) (uint64, error) {
	if team.Deleted || team.OwnerAccount != account {
		return 0, errors.New("team variables are not turned on; the team's owner does it once with pb env team create " + team.TeamID + ". You can still set variables for your own machines")
	}
	for _, member := range team.Members {
		if member.AccountID == account && member.Active && member.Role == "owner" && member.MembershipGeneration > 0 {
			return member.MembershipGeneration, nil
		}
	}
	return 0, errors.New("current account is not the accepted team owner")
}

func runVaultTeamCreate(command *cobra.Command, teamID string) error {
	if !vaultCommandIdentifier(teamID) {
		return invocationError(errors.New("team must be a valid account identifier"))
	}
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	client, err := backendForCommand(command)
	if err != nil {
		return err
	}
	expectedGeneration := uint64(0)
	membershipGeneration := uint64(1)
	team, getErr := client.GetTeamDetails(command.Context(), teamID)
	if getErr == nil {
		expectedGeneration = team.Generation
		membershipGeneration = 0
		for _, member := range team.Members {
			if member.AccountID == manager.AccountID && member.Active && member.Role == "owner" {
				membershipGeneration = member.MembershipGeneration
			}
		}
		if membershipGeneration == 0 {
			return errors.New("current account is not the accepted team owner")
		}
	} else if !api.IsNotFound(getErr) {
		return getErr
	}
	if err := manager.CreateTeamAt(command.Context(), teamID, expectedGeneration, membershipGeneration); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	return writeVaultMutationResult(command, map[string]any{"team": teamID, "created": true}, "Team variables are on for "+teamID+". Give members the key with pb env team grant "+teamID+" <account>.")
}

func runVaultTeamGrant(command *cobra.Command, teamID, accountID string) error {
	if !vaultCommandIdentifier(teamID) || !vaultCommandIdentifier(accountID) {
		return invocationError(errors.New("team and account must be valid account identifiers"))
	}
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	if err := manager.GrantTeam(command.Context(), teamID, accountID); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	return writeVaultMutationResult(command, map[string]any{"team": teamID, "account": accountID, "granted": true}, fmt.Sprintf("Gave %s the key to team %s's variables.", accountID, teamID))
}

func runVaultTeamRotate(command *cobra.Command, teamID string) error {
	if !vaultCommandIdentifier(teamID) {
		return invocationError(errors.New("team must be a valid account identifier"))
	}
	confirmation, _ := command.Flags().GetString("confirm")
	if confirmation != "ROTATE ENV TEAM "+teamID {
		return invocationError(errors.New("team rotation requires --confirm `ROTATE ENV TEAM <team>`"))
	}
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	if err := manager.RotateTeam(command.Context(), teamID, nil, false); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	if err := refreshENVLayers(command, manager, true); err != nil {
		return err
	}
	return writeVaultMutationResult(command, map[string]any{"team": teamID, "rotated": true, "values_preserved": true}, fmt.Sprintf("Replaced team %s's key. Its variables stay.", teamID))
}

func runVaultTeamRevoke(command *cobra.Command, teamID string, remove []string, totalLoss bool, confirmation string) error {
	if !vaultCommandIdentifier(teamID) {
		return invocationError(errors.New("team must be a valid account identifier"))
	}
	if totalLoss {
		if len(remove) != 0 || confirmation != "RESET ENV TEAM "+teamID {
			return invocationError(errors.New("--total-loss requires --confirm `RESET ENV TEAM <team>` and no --remove flags"))
		}
	} else {
		if confirmation != "ROTATE ENV TEAM "+teamID {
			return invocationError(errors.New("team revoke requires --confirm `ROTATE ENV TEAM <team>`"))
		}
	}
	seen := make(map[string]struct{}, len(remove))
	for _, accountID := range remove {
		if !vaultCommandIdentifier(accountID) {
			return invocationError(errors.New("removed accounts must be valid account identifiers"))
		}
		if _, ok := seen[accountID]; ok {
			return invocationError(errors.New("an account may be removed only once"))
		}
		seen[accountID] = struct{}{}
	}
	manager, err := envDependenciesOf(command.Context()).passwordVault(command)
	if err != nil {
		return err
	}
	if err := manager.RotateTeam(command.Context(), teamID, append([]string(nil), remove...), totalLoss); err != nil {
		return safeEnvironmentVariableCommandError(command.Context(), err)
	}
	if err := refreshENVLayers(command, manager, true); err != nil {
		return err
	}
	return writeVaultMutationResult(command, map[string]any{"team": teamID, "rotated": true, "removed_accounts": remove, "values_discarded": totalLoss}, fmt.Sprintf("Replaced team %s's key.", teamID))
}
