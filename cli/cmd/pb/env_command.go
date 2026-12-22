package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	"github.com/pinksaucepasta/paperboat/shared/envname"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func safeCommandFailureFor(message string, cause error) error {
	if cause == nil {
		return errors.New(message)
	}
	return envCommandError(cause, message)
}

// Only explicitly selected user input files can turn a proven missing,
// inaccessible or invalid file into an invocation error. Internal storage
// callers retain their operational failure classification.
func userInputFileError(message string, cause error) error {
	if onlyEnvironmentFailureLeaves(cause, func(leaf error) bool {
		return errors.Is(leaf, errOwnerOnlyFileInvalid) || errors.Is(leaf, os.ErrNotExist) || errors.Is(leaf, os.ErrPermission)
	}) {
		return usageError{err: cause, publicMessage: message}
	}
	return safeCommandFailureFor(message, cause)
}

type environmentCauseFrame struct {
	err      error
	inMarker bool
}

type environmentCauseInspection struct {
	valid           bool
	allLeavesMatch  bool
	allLeavesMarked bool
	hasJoin         bool
	markerHasJoin   bool
	foundMarker     bool
	leaves          int
}

// inspectEnvironmentCause bounds cause traversal and supports the few ENV
// product decisions that must distinguish a pure state from mixed failures.
func inspectEnvironmentCause(err error, matchesLeaf, isMarker func(error) bool) environmentCauseInspection {
	result := environmentCauseInspection{valid: err != nil, allLeavesMatch: true, allLeavesMarked: true}
	if err == nil {
		return result
	}
	pending := make([]environmentCauseFrame, 0, 16)
	pending = append(pending, environmentCauseFrame{err: err})
	steps := 0
	for len(pending) != 0 {
		if steps == 16 {
			result.valid = false
			return result
		}
		frame := pending[0]
		pending = pending[1:]
		steps++
		if frame.err == nil {
			result.valid = false
			return result
		}
		value := reflect.ValueOf(frame.err)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				result.valid = false
				return result
			}
		}
		if isMarker != nil && isMarker(frame.err) {
			frame.inMarker = true
			result.foundMarker = true
		}
		if joined, ok := frame.err.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			result.hasJoin = result.hasJoin || len(children) > 1
			if frame.inMarker && len(children) != 1 {
				result.markerHasJoin = true
			}
			if len(children) == 0 || len(pending)+len(children) > 16-steps {
				result.valid = false
				return result
			}
			for _, child := range children {
				pending = append(pending, environmentCauseFrame{err: child, inMarker: frame.inMarker})
			}
			continue
		}
		if wrapped, ok := frame.err.(interface{ Unwrap() error }); ok {
			child := wrapped.Unwrap()
			if child != nil {
				if len(pending)+1 > 16-steps {
					result.valid = false
					return result
				}
				pending = append(pending, environmentCauseFrame{err: child, inMarker: frame.inMarker})
				continue
			}
		}
		result.leaves++
		if matchesLeaf != nil && !matchesLeaf(frame.err) && !frame.inMarker {
			result.allLeavesMatch = false
		}
		if !frame.inMarker {
			result.allLeavesMarked = false
		}
	}
	return result
}

// onlyEnvironmentFailureLeaves accepts an expected product state only when
// every bounded leaf agrees. A joined filesystem or transport failure must not
// be presented as an ordinary vault state.
func onlyEnvironmentFailureLeaves(err error, matches func(error) bool) bool {
	if matches == nil {
		return false
	}
	inspection := inspectEnvironmentCause(err, matches, nil)
	return inspection.valid && inspection.leaves != 0 && inspection.allLeavesMatch
}

// The manager owns proven in-memory verification failures while retaining
// their decoder causes. Independent failures outside that owner remain faults.
func onlyEnvironmentIntegrityFailure(err error) bool {
	inspection := inspectEnvironmentCause(err, func(leaf error) bool {
		return leaf == environmentmanager.ErrIntegrity
	}, environmentmanager.OwnsIntegrityFailure)
	return inspection.valid && inspection.leaves > 0 && inspection.allLeavesMatch && !inspection.markerHasJoin
}

func environmentFailureContainsJoin(err error) bool {
	inspection := inspectEnvironmentCause(err, nil, nil)
	return !inspection.valid || inspection.hasJoin
}

func environmentAPIErrorForRecovery(err error) (*api.APIError, bool) {
	if environmentFailureContainsJoin(err) {
		return nil, false
	}
	var rejected *api.APIError
	if !errors.As(err, &rejected) {
		return nil, false
	}
	if cause := rejected.Unwrap(); cause != nil && !commandAPIStatusMetadataOnly(cause, rejected.Status) {
		return nil, false
	}
	return rejected, true
}

func environmentFailureHasMarker(err error, isMarker func(error) bool) bool {
	if isMarker == nil {
		return false
	}
	inspection := inspectEnvironmentCause(err, nil, isMarker)
	return inspection.valid && inspection.foundMarker
}

func onlyEnvironmentFailureUnderMarker(err error, isMarker func(error) bool) bool {
	if isMarker == nil {
		return false
	}
	inspection := inspectEnvironmentCause(err, nil, isMarker)
	return inspection.valid && inspection.leaves != 0 && inspection.foundMarker && inspection.allLeavesMarked && !inspection.markerHasJoin
}

func onlyEnvironmentLayerRefreshConflict(err error) bool {
	return onlyEnvironmentFailureUnderMarker(err, func(cause error) bool {
		_, ok := cause.(*environmentmanager.LayerRefreshConflict)
		return ok
	})
}

type environmentVariableTarget struct {
	teamID      string
	machineID   string
	machineName string
}

// environmentPlacesGuide explains the whole model once, in the words the console uses.
const environmentPlacesGuide = "A variable is set for one of these:\n" +
	"  all your machines    pb env set <name>\n" +
	"  one machine          pb env set <name> --machine <machine>\n" +
	"  everyone in a team   pb env set <name> --team\n" +
	environmentPrecedence + " pb env list --machine <machine> shows which one a machine uses.\n\n" +
	"Values are encrypted on this computer; Paperboat can't read them. A vault (pb env vault) is a separate set of " +
	"variables for machines made from a recipe."

func environmentVariablesCobraCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "env",
		Short: "Set environment variables for your machines or your team",
		Long:  environmentPlacesGuide + "\n\n" + envNamesAgentGuide,
		Args:  commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			if !environmentVariableTerminal(command) {
				return command.Help()
			}
			return runEnvironmentVariablesTUI(command)
		},
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "List variables and who each is set for",
		Long: "List your variables and who each is set for; values are never printed. --machine shows what that machine gets " +
			"and which value it uses when a name is set more than once.\n\nThis needs your variables unlocked (pb env unlock). " +
			"pb env names lists what commands on this machine receive, without the password.",
		Example: "  pb env list\n  pb env list --machine web-1\n  pb env list --team",
		Args:    commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			team, machine, _, err := placeFlags(command)
			if err != nil {
				return err
			}
			jsonOutput, _ := command.Flags().GetBool("json")
			return listEnvironmentVariables(command, team, machine, jsonOutput)
		},
	}
	addPlaceFlags(list, "")
	list.Flags().Bool("json", false, "print names as JSON, never values")

	set := &cobra.Command{
		Use:   "set <name>",
		Short: "Set a variable; the value is typed hidden or read from stdin or a file",
		Long: "Set a variable for all your machines, one machine (--machine) or your team (--team). Setting a name again " +
			"replaces its value. New terminals and commands get the change.",
		Example: "  pb env set API_KEY\n  pb env set API_KEY --machine web-1\n  printf %s \"$SECRET\" | pb env set API_KEY --value-stdin",
		Args:    commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			team, machine, vault, err := placeFlags(command)
			if err != nil {
				return err
			}
			valueStdin, _ := command.Flags().GetBool("value-stdin")
			valueFile, _ := command.Flags().GetString("value-file")
			jsonOutput, _ := command.Flags().GetBool("json")
			if jsonOutput && !valueStdin && strings.TrimSpace(valueFile) == "" {
				return localArgumentError("env set with --json requires --value-stdin or --value-file")
			}
			if vault != "" {
				if err := environmentVariableNameError(args[0]); err != nil {
					return err
				}
				value, err := readEnvironmentVariableValueFile(command, valueStdin, valueFile)
				if err != nil {
					return err
				}
				defer clear(value)
				if err := changeNamedVaultValues(command, vault, map[string][]byte{args[0]: value}, false); err != nil {
					return err
				}
				if !jsonOutput {
					_, err = fmt.Fprintf(command.OutOrStdout(), "Set %s in vault %s.\n", args[0], vault)
					return err
				}
			} else if err := setEnvironmentVariableForScope(command, team, machine, args[0], valueStdin, valueFile); err != nil {
				return err
			}
			if jsonOutput {
				return writeCLIJSON(command.OutOrStdout(), map[string]any{"name": args[0], "team": team, "machine": machine, "vault": vault, "configured": true})
			}
			return nil
		},
	}
	addPlaceFlags(set, "a vault that recipes read (pb env vault list)")
	set.Flags().Bool("value-stdin", false, "read the value from stdin, exactly as sent")
	set.Flags().String("value-file", "", "read the value from a file (absolute path), exactly as it is")
	set.Flags().Bool("json", false, "print the result as JSON, never the value")

	unset := &cobra.Command{
		Use:     "unset <name>",
		Short:   "Remove a variable",
		Long:    "Remove the value set for all your machines, or for one machine (--machine) or your team (--team). Only that value goes: one set for another place stays, and is then the one your machines use. Open terminals keep the old value.",
		Example: "  pb env unset API_KEY\n  pb env unset API_KEY --machine web-1",
		Args:    commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			team, machine, vault, err := placeFlags(command)
			if err != nil {
				return err
			}
			jsonOutput, _ := command.Flags().GetBool("json")
			if vault != "" {
				if err := changeNamedVaultValues(command, vault, map[string][]byte{args[0]: nil}, true); err != nil {
					return err
				}
				if !jsonOutput {
					_, err = fmt.Fprintf(command.OutOrStdout(), "Unset %s in vault %s.\n", args[0], vault)
					return err
				}
			} else if err := unsetEnvironmentVariableForScope(command, team, machine, args[0]); err != nil {
				return err
			}
			if jsonOutput {
				return writeCLIJSON(command.OutOrStdout(), map[string]any{"name": args[0], "team": team, "machine": machine, "vault": vault, "configured": false})
			}
			return nil
		},
	}
	addPlaceFlags(unset, "a vault that recipes read (pb env vault list)")
	addYesFlag(unset)
	unset.Flags().Bool("json", false, "print the result as JSON")

	root.AddCommand(list, set, unset)
	addEnvironmentImportCommand(root)
	addEnvironmentNamesCommand(root)
	addVaultScopeCommands(root)
	addPasswordVaultCommands(root)
	addNamedVaultCommands(root)
	addEnvironmentHookCommand(root)
	addEnvironmentRunCommands(root)
	return root
}

func environmentVariableTerminal(command *cobra.Command) bool {
	if input, ok := command.InOrStdin().(*os.File); ok && input != nil {
		return term.IsTerminal(int(input.Fd()))
	}
	return false
}

func environmentVariableTargetForCommand(command *cobra.Command, client *api.Client, requested string) (environmentVariableTarget, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return environmentVariableTarget{}, nil
	}
	machine, err := envDependenciesOf(command.Context()).resolveMachine(command.Context(), client, requested)
	if err != nil {
		return environmentVariableTarget{}, friendlyCommandError(err)
	}
	if !machineSupportsEnvironmentInjection(machine) {
		return environmentVariableTarget{}, errors.New("Environment management is disabled on this machine")
	}
	return environmentVariableTarget{machineID: machine.ID, machineName: machine.Alias}, nil
}

func machineSupportsEnvironmentInjection(machine api.UserMachine) bool {
	return machine.Capabilities.EnvironmentInjection.Configured
}

func environmentVariableMachines(machines []api.UserMachine) []api.UserMachine {
	filtered := make([]api.UserMachine, 0, len(machines))
	for _, machine := range machines {
		if machineSupportsEnvironmentInjection(machine) {
			filtered = append(filtered, machine)
		}
	}
	return filtered
}

func readEnvironmentVariableValueFile(command *cobra.Command, valueStdin bool, valueFile string) ([]byte, error) {
	valueFile = strings.TrimSpace(valueFile)
	if valueStdin && valueFile != "" {
		return nil, localArgumentError("choose --value-stdin or --value-file, not both")
	}
	if valueFile != "" {
		if !filepath.IsAbs(valueFile) {
			return nil, localArgumentError("--value-file requires an absolute path")
		}
		file, err := os.Open(valueFile)
		if err != nil {
			return nil, userInputFileError("could not read --value-file; check its path and permissions", err)
		}
		value, readErr := readBoundedEnvironmentVariableStdin(file)
		closeErr := file.Close()
		if readErr != nil || closeErr != nil {
			clear(value)
			cause := errors.Join(readErr, closeErr)
			return nil, safeCommandFailureFor("could not read environment variable value file", cause)
		}
		return value, nil
	}
	input := command.InOrStdin()
	isTTY := environmentVariableTerminal(command)
	if valueStdin {
		if isTTY {
			return nil, localArgumentError("--value-stdin is only available when stdin is not a terminal")
		}
		return readBoundedEnvironmentVariableStdin(input)
	}
	if !isTTY {
		return nil, localArgumentError("set requires --value-stdin when stdin is not a terminal")
	}
	file, ok := input.(*os.File)
	if !ok || file == nil {
		return nil, localArgumentError("set requires an interactive terminal for hidden input")
	}
	return prompt.Secret(prompt.SecretOptions{Context: command.Context(),
		Title:       "Set environment variable",
		Description: "Value is hidden and can be empty",
		Placeholder: "value",
		Stdin:       file,
		Output:      command.ErrOrStderr(),
		MaxBytes:    api.MaximumEnvironmentVariableValueBytes,
	})
}

func readBoundedEnvironmentVariableStdin(input io.Reader) ([]byte, error) {
	value, err := io.ReadAll(io.LimitReader(input, api.MaximumEnvironmentVariableValueBytes+1))
	if err != nil {
		clear(value)
		return nil, safeCommandFailureFor("could not read environment variable value", err)
	}
	if err := environmentVariableValueError(value); err != nil {
		clear(value)
		return nil, localArgumentError(err.Error())
	}
	return value, nil
}

// environmentVariableValueError says why value cannot be stored; the sentences hold no input.
func environmentVariableValueError(value []byte) error {
	switch {
	case len(value) > api.MaximumEnvironmentVariableValueBytes:
		return errors.New("environment variable value exceeds 32767 bytes")
	case bytes.IndexByte(value, 0) >= 0:
		return errors.New("environment variable value contains NUL")
	case !utf8.Valid(value):
		return errors.New("environment variable value must be valid UTF-8")
	}
	return nil
}

func writeEnvironmentRecoveryFile(path string, value []byte) (resultErr error) {
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) || len(value) == 0 || bytes.ContainsAny(value, "\x00\r\n") {
		return errors.New("ENV recovery output is invalid")
	}
	parent := filepath.Dir(path)
	info, err := os.Lstat(parent)
	if err != nil {
		return safeCommandFailureFor("ENV recovery output directory is invalid", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("ENV recovery output directory is invalid")
	}
	file, err := createEnvironmentRecoveryFile(path)
	if err != nil {
		return safeCommandFailureFor("could not create ENV recovery-key file", err)
	}
	created := true
	defer func() {
		if file != nil {
			if err := file.Close(); err != nil {
				resultErr = errors.Join(resultErr, safeCommandFailureFor("could not close ENV recovery-key file", err))
			}
		}
		if resultErr != nil && created {
			removeErr := os.Remove(path)
			if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				resultErr = errors.Join(resultErr, safeCommandFailureFor("could not remove incomplete ENV recovery-key file", removeErr))
			} else if syncErr := syncEnvironmentRecoveryDirectory(parent); syncErr != nil {
				resultErr = errors.Join(resultErr, safeCommandFailureFor("could not sync ENV recovery output directory after cleanup", syncErr))
			}
		}
	}()
	payload := make([]byte, 0, len(value)+1)
	payload = append(payload, value...)
	payload = append(payload, '\n')
	defer clear(payload)
	if _, err := file.Write(payload); err != nil {
		return safeCommandFailureFor("could not write ENV recovery-key file", err)
	}
	if err := file.Sync(); err != nil {
		return safeCommandFailureFor("could not sync ENV recovery-key file", err)
	}
	if err := file.Close(); err != nil {
		file = nil
		return safeCommandFailureFor("could not close ENV recovery-key file", err)
	}
	file = nil
	if err := syncEnvironmentRecoveryDirectory(parent); err != nil {
		return safeCommandFailureFor("could not sync ENV recovery output directory", err)
	}
	created = false
	return nil
}

func safeEnvironmentVariableCommandError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if onlyEnvironmentFailureUnderMarker(err, func(cause error) bool { _, ok := cause.(*environmentmanager.ScopeRefreshConflict); return ok }) {
		var sourceConflict *environmentmanager.ScopeRefreshConflict
		if errors.As(err, &sourceConflict) && sourceConflict.EpochChanged {
			return envCommandError(err, "The key to these variables changed meanwhile; nothing was overwritten. Run `pb env unlock`, then make the change again.")
		}
		return envCommandError(err, "These variables changed meanwhile; nothing was overwritten. Check `pb env list`, then make the change again.")
	}
	if environmentFailureHasMarker(err, func(cause error) bool { _, ok := cause.(*environmentmanager.ScopePublicationPending); return ok }) {
		if rejected, ok := environmentAPIErrorForRecovery(err); ok && rejected.Code == "team_entitlement_required" {
			return envCommandError(err, "The change is not saved yet: team variables need an active Team plan. Activate Team Billing, then run `pb env resume`.")
		}
		return envCommandError(err, "Paperboat did not confirm the change. Run `pb env resume` before changing anything else.")
	}
	if environmentFailureHasMarker(err, func(cause error) bool {
		_, ok := cause.(*environmentmanager.LayerPublicationPending)
		return ok
	}) {
		return &envHostRefreshFailure{cause: err, publicationPending: true}
	}
	if environmentFailureHasMarker(err, func(cause error) bool {
		_, ok := cause.(*environmentmanager.LayerRefreshConflict)
		return ok
	}) {
		return &envHostRefreshFailure{cause: err}
	}
	var nameConflict *environmentmanager.NameCaseConflict
	if errors.As(err, &nameConflict) {
		return envCommandError(err, fmt.Sprintf("Windows treats %s and %s as the same variable, so both cannot be set for the same machines. Nothing was changed; unset %s or choose another name.", nameConflict.Name, nameConflict.Existing, nameConflict.Existing))
	}
	switch {
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultPending) }):
		return envCommandError(err, "An earlier change is unfinished; run `pb env resume`, then try again")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultTeamGrantRequired) }):
		return envCommandError(err, "You don't have this team's current key; ask an owner or admin for it, then run `pb env grants sync`")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return leaf == config.ErrSecretNotFound }):
		// The account's vault record is absent here: ENV was never set up or unlocked on this computer. Offline that
		// cannot be told from an account that uses ENV: unlocking needs Paperboat.
		if paperboatUnreachable(ctx) {
			return envCommandError(environmentmanager.ErrVaultNotSetUp, envNeedsOnlineMessage)
		}
		return envCommandError(environmentmanager.ErrVaultNotSetUp, envNotSetUpMessage)
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrNoRotationInProgress) }):
		return envCommandError(err, "No key replacement is in progress; nothing was changed.")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultLocked) }):
		return envCommandError(err, "Your variables are locked on this computer; run `pb env unlock` first")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultTeamTooLarge) }):
		return envCommandError(err, environmentmanager.ErrVaultTeamTooLarge.Error())
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultChanged) }):
		return envCommandError(err, "Your variables changed on another device; run `pb env unlock`, then try again")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVariableNotConfigured) }):
		return envCommandError(err, "that variable is not set there; pb env list shows where each one is set")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrAuthorityFork) }):
		return envCommandError(err, "Your variables here don't match the server's; run `pb env unlock`, then try again")
	case onlyEnvironmentIntegrityFailure(err):
		return envCommandError(err, "encrypted ENV vault verification failed")
	}
	if apiErr, ok := environmentAPIErrorForRecovery(err); ok {
		// API mutations sanitize the server response before it reaches this
		// helper. Keep conflict recovery useful, but derive the text only from
		// the stable code so arbitrary server details can never be printed.
		switch apiErr.Code {
		case "version_conflict", "precondition_failed":
			return envCommandError(err, "These variables changed meanwhile; nothing was changed. Run the command again.")
		case "vault_conflict":
			return envCommandError(err, "Your variables changed on another device; run `pb env unlock`, then try again")
		case "vault_team_too_large":
			return envCommandError(err, environmentmanager.ErrVaultTeamTooLarge.Error())
		case "rotation_required":
			return envCommandError(err, "The key has to be replaced first; run `pb env rotate` for your own variables or `pb env team rotate <team>` for a team's, then try again")
		case "key_authorization_required":
			return envCommandError(err, "You don't have the key to these variables; run `pb env grants sync`, then try again")
		case "team_entitlement_required":
			return envCommandError(err, "Team variables need an active Team plan. Activate Team Billing, then try again, or run `pb env resume` for a change that is unfinished.")
		case "record_capacity_exceeded":
			return envCommandError(err, "No room: at most 128 variables and 256 KiB can be set for one of all your machines, one machine or a team. Nothing was changed; unset a variable, or run `pb env rotate` if you removed many, then try again.")
		case "forbidden":
			return envCommandError(err, "You do not have write access to these variables; nothing was changed. Ask a team admin for it, then try again.")
		case "operation_conflict":
			return envCommandError(err, "An earlier change is unfinished; run `pb env resume`, then try again")
		}
	}
	// A submitted value must not be retained in arbitrary transport or server
	// error text, even if it was escaped or embedded in structured details.
	return envCommandError(err, "environment variable update failed")
}

const envNeedsOnlineMessage = "ENV needs Paperboat online: this computer has no variables yet and Paperboat is unreachable, so it cannot tell whether this account uses ENV. Nothing was changed; run it again once `pb status` shows Paperboat is reachable."

// paperboatUnreachable asks the local daemon whether the control plane is unavailable.
func paperboatUnreachable(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, daemonSnapshotLookupTimeout)
	defer cancel()
	snapshot, err := hostDependenciesOf(ctx).readSnapshot(ctx)
	if err != nil {
		return false
	}
	for _, item := range snapshot.Health {
		if item.Code == "control_plane_unavailable" {
			return true
		}
	}
	return false
}

const envNotSetUpMessage = "ENV is not set up for this account on this computer; nothing was changed. Run `pb env unlock` if this account already uses ENV, or `pb env init` to set it up."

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
		selection, selectErr := selector.Choose(selector.Options{Context: command.Context(),
			Title:    "Environment variables",
			Subtitle: "Who should get them? The closest value wins.",
			Items:    items,
			Empty:    "No machine scopes are available",
			Footer:   "↑/↓ move  type to filter  enter open  esc exit",
			Stdin:    os.Stdin,
			Output:   command.ErrOrStderr(),
		})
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
		if err := runEnvironmentVariableScopeTUI(command, client, target); err != nil && !errors.Is(err, selector.ErrCanceled) {
			return err
		}
	}
}

func environmentVariableScopePickerItemsFor(machines []api.UserMachine, workspace string) []selector.Item {
	description, where := "Every machine you sign in on gets them", ""
	if workspace != "personal" {
		description, where = "Only you; wins over the team's value", " in team "+workspace
	}
	items := []selector.Item{{ID: "workspace", Title: "All your machines", Description: description, Search: workspace + " all my personal global"}}
	if workspace != "personal" {
		items = append([]selector.Item{{ID: "team-global", Title: "Team " + workspace, Description: "Everyone in the team with access gets them", Search: workspace + " shared team"}}, items...)
	}
	for _, machine := range environmentVariableMachines(machines) {
		items = append(items, selector.Item{ID: machine.ID, Title: machine.Alias + " only", Description: "Wins on this machine" + where + "  ·  " + machineStatusSummary(machine), Search: machine.ID + " " + machine.Alias})
	}
	return items
}

func environmentVariableScopeActions(metadata vaultScopeMetadata, canEdit bool) []selector.Item {
	items := []selector.Item{{ID: "read-only", Title: "Names only", Description: "You can't change these variables; values are never shown"}}
	if canEdit {
		items = []selector.Item{{ID: "set", Title: "+ Add variable", Description: "Add or replace; the value is typed hidden", Search: "set add update", Action: true}}
	}
	for _, name := range metadata.Names {
		action := "show:"
		if canEdit {
			action = "unset:"
		}
		description := "value hidden"
		if canEdit {
			description = "value hidden · enter to remove"
		}
		items = append(items, selector.Item{ID: action + name, Title: name, Description: description, Search: name})
	}
	return items
}

func environmentVariablePickerScope(workspace, account string, target environmentVariableTarget) (vaultScopeTarget, error) {
	if target.teamID != "" {
		if workspace == "personal" || target.teamID != workspace || target.machineID != "" {
			return vaultScopeTarget{}, errors.New("shared Team ENV must belong to the active Team workspace")
		}
		return vaultScopeTarget{kind: "team", owner: workspace, label: "team " + workspace}, nil
	}
	label := "all your machines"
	if target.machineID != "" {
		label = firstNonEmpty(target.machineName, target.machineID) + " only"
	}
	if workspace != "personal" {
		label += ", in team " + workspace
	}
	return vaultScopeTarget{kind: "personal", owner: account, machine: target.machineID, label: label}, nil
}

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
		data, ok := manager.Client.(environmentmanager.VaultDataClient)
		if !ok {
			return environmentmanager.ErrIntegrity
		}
		teamState, getErr := data.GetVaultTeam(command.Context(), scope.owner)
		if api.IsNotFound(getErr) {
			team, err := client.GetTeamDetails(command.Context(), scope.owner)
			if err != nil {
				return friendlyCommandError(err)
			}
			membership, err := vaultTeamInitializationMembership(team, manager.AccountID)
			if err != nil {
				return err
			}
			confirmed, err := prompt.Confirm(prompt.ConfirmOptions{Context: command.Context(), Title: "Turn on team variables?", Description: "They are encrypted with a key only members you give it to hold.", Stdin: os.Stdin, Output: command.ErrOrStderr()})
			if err != nil {
				return err
			}
			if !confirmed {
				return selector.ErrCanceled
			}
			if err := manager.CreateTeamAt(command.Context(), scope.owner, team.Generation, membership); err != nil {
				return safeEnvironmentVariableCommandError(command.Context(), err)
			}
			if err := refreshENVLayers(command, manager, true); err != nil {
				return err
			}
		} else if getErr != nil {
			return safeEnvironmentVariableCommandError(command.Context(), getErr)
		} else {
			canEdit = false
			for _, member := range teamState.Members {
				if member.AccountID == manager.AccountID && member.Active && member.EnvPermission == "write" {
					canEdit = true
				}
			}
		}
	}
	for {
		metadata, err := readVaultScopeMetadata(command.Context(), manager, scope)
		if err != nil {
			return safeEnvironmentVariableCommandError(command.Context(), err)
		}
		items := environmentVariableScopeActions(metadata, canEdit)
		selection, selectErr := selector.Choose(selector.Options{Context: command.Context(),
			Title:    "Environment variables",
			Subtitle: "Set for " + scope.label,
			Items:    items,
			Empty:    "No variables configured",
			Footer:   "↑/↓ move  enter select  esc back",
			Stdin:    os.Stdin,
			Output:   command.ErrOrStderr(),
		})
		if selectErr != nil {
			return selectErr
		}
		if selection.ID == "read-only" || strings.HasPrefix(selection.ID, "show:") {
			continue
		}
		if selection.ID == "set" {
			name, promptErr := prompt.Text(prompt.TextOptions{Context: command.Context(),
				Title:       "Variable name",
				Description: "Letters, numbers, and underscores; values stay hidden",
				Placeholder: "NAME",
				Stdin:       os.Stdin,
				Output:      command.ErrOrStderr(),
				Validate: func(value string) error {
					return envname.Check(value)
				},
			})
			if errors.Is(promptErr, prompt.ErrCanceled) {
				continue
			}
			if promptErr != nil {
				return promptErr
			}
			value, valueErr := prompt.Secret(prompt.SecretOptions{Context: command.Context(), Title: "Variable value", Description: "The value is hidden; press Enter to store an empty value", Stdin: os.Stdin, Output: command.ErrOrStderr(), MaxBytes: api.MaximumEnvironmentVariableValueBytes})
			if errors.Is(valueErr, prompt.ErrCanceled) {
				continue
			}
			if valueErr != nil {
				return valueErr
			}
			setErr := homeLoading(command, "Environment variables", "Encrypting and saving "+name, func(ctx context.Context) (err error) {
				if manager.WindowsNames, err = scopeReachesWindows(ctx, client, scope); err == nil {
					err = manager.SetScopeVariable(ctx, scope.kind, scope.owner, scope.machine, name, value)
				}
				return err
			})
			clear(value)
			if setErr != nil {
				return safeEnvironmentVariableCommandError(command.Context(), setErr)
			}
			if err := refreshENVRecordScope(command, manager, scope.kind, scope.owner, scope.machine); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(command.ErrOrStderr(), "Set %s for %s.\n", name, scope.label)
			continue
		}
		name := strings.TrimPrefix(selection.ID, "unset:")
		confirmed, confirmErr := prompt.Confirm(prompt.ConfirmOptions{Context: command.Context(), Title: "Remove " + name + "?", Description: "New terminals and commands stop getting it.", Stdin: os.Stdin, Output: command.ErrOrStderr()})
		if errors.Is(confirmErr, prompt.ErrCanceled) || confirmErr != nil {
			if confirmErr != nil && !errors.Is(confirmErr, prompt.ErrCanceled) {
				return confirmErr
			}
			continue
		}
		if !confirmed {
			continue
		}
		deleteErr := homeLoading(command, "Environment variables", "Removing "+name, func(ctx context.Context) error {
			return manager.RemoveScopeVariable(ctx, scope.kind, scope.owner, scope.machine, name)
		})
		if deleteErr != nil {
			return safeEnvironmentVariableCommandError(command.Context(), deleteErr)
		}
		if err := refreshENVRecordScope(command, manager, scope.kind, scope.owner, scope.machine); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(command.ErrOrStderr(), "Unset %s for %s.\n", name, scope.label)
	}
}

// environmentVariableNameError is the one name rule (shared/envname) as a command argument error that tells the
// person what is wrong; the sentences hold no input.
func environmentVariableNameError(name string) error {
	if err := envname.Check(name); err != nil {
		return localArgumentError(err.Error())
	}
	return nil
}
