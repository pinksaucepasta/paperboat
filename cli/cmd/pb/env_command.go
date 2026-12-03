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

const environmentVariableScopePersonal = "personal"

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

func environmentVariablesCobraCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "env",
		Short: "Manage automatic global ENV and device overrides",
		Long: "Manage encrypted ENV values by personal, team or machine scope. Vault commands control key custody, while " +
			"set and unset change exact values. Listing shows metadata without revealing a value.\n\n" + envNamesAgentGuide,
		Args: commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			if !environmentVariableTerminal(command) {
				return command.Help()
			}
			return runEnvironmentVariablesTUI(command)
		},
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "List configured environment-variable metadata",
		Long: "List the names configured in one scope (yours, or --team, or --machine), for managing ENV from your own " +
			"CLI; this reads your unlocked vault and never prints values. To see which names commands on this machine " +
			"receive, merged across scopes and without a vault password, run `pb env names`.",
		Args: commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			team, _ := command.Flags().GetString("team")
			machine, _ := command.Flags().GetString("machine")
			jsonOutput, _ := command.Flags().GetBool("json")
			return listEnvironmentVariablesForScope(command, team, machine, jsonOutput)
		},
	}
	list.Flags().String("team", "", "team scope; defaults to this account's personal scope")
	list.Flags().String("machine", "", "Private device override in the active workspace; omitted uses your global values")
	list.Flags().Bool("json", false, "print redacted JSON metadata")

	set := &cobra.Command{
		Use:   "set <name>",
		Short: "Set one environment variable through a hidden prompt or bounded stdin",
		Args:  commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			team, _ := command.Flags().GetString("team")
			machine, _ := command.Flags().GetString("machine")
			valueStdin, _ := command.Flags().GetBool("value-stdin")
			valueFile, _ := command.Flags().GetString("value-file")
			jsonOutput, _ := command.Flags().GetBool("json")
			if jsonOutput && !valueStdin && strings.TrimSpace(valueFile) == "" {
				return localArgumentError("env set with --json requires --value-stdin or --value-file")
			}
			if vault, _ := command.Flags().GetString("vault"); vault != "" {
				if team != "" || machine != "" {
					return localArgumentError("--vault cannot be combined with --team or --machine")
				}
				if err := environmentVariableNameError(args[0]); err != nil {
					return err
				}
				value, err := readEnvironmentVariableValueFile(command, valueStdin, valueFile)
				if err != nil {
					return err
				}
				defer clear(value)
				if value == nil {
					value = []byte{}
				}
				if err := changeNamedVaultValue(command, vault, args[0], value); err != nil {
					return err
				}
			} else if err := setEnvironmentVariableForScope(command, team, machine, args[0], valueStdin, valueFile); err != nil {
				return err
			}
			if jsonOutput {
				return writeCLIJSON(command.OutOrStdout(), map[string]any{"name": args[0], "team": team, "machine": machine, "configured": true})
			}
			return nil
		},
	}
	set.Flags().String("team", "", "team scope; cannot be combined with --machine")
	set.Flags().String("machine", "", "Private device override in the active workspace; omitted uses your global values")
	set.Flags().String("vault", "", "set the value in this named vault (pb env vault list) instead of your ENV")
	set.Flags().Bool("value-stdin", false, "read the raw value from non-interactive stdin")
	set.Flags().String("value-file", "", "read the raw value from an absolute file path")
	set.Flags().Bool("json", false, "print redacted JSON metadata")

	unset := &cobra.Command{
		Use:   "unset <name>",
		Short: "Remove one environment variable",
		Args:  commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			team, _ := command.Flags().GetString("team")
			machine, _ := command.Flags().GetString("machine")
			if vault, _ := command.Flags().GetString("vault"); vault != "" {
				if team != "" || machine != "" {
					return localArgumentError("--vault cannot be combined with --team or --machine")
				}
				if err := changeNamedVaultValue(command, vault, args[0], nil); err != nil {
					return err
				}
			} else if err := unsetEnvironmentVariableForScope(command, team, machine, args[0]); err != nil {
				return err
			}
			if jsonOutput, _ := command.Flags().GetBool("json"); jsonOutput {
				return writeCLIJSON(command.OutOrStdout(), map[string]any{"name": args[0], "team": team, "machine": machine, "configured": false})
			}
			return nil
		},
	}
	unset.Flags().String("team", "", "team scope; cannot be combined with --machine")
	unset.Flags().String("machine", "", "Private device override in the active workspace; omitted uses your global values")
	unset.Flags().String("vault", "", "remove the name from this named vault instead of your ENV")
	unset.Flags().String("confirm", "", "six-character confirmation code from the preview")
	unset.Flags().Bool("json", false, "print redacted JSON metadata")

	root.AddCommand(list, set, unset)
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

func setEnvironmentVariable(command *cobra.Command, requestedMachine, name string, valueStdin bool) error {
	return setEnvironmentVariableForScope(command, "", requestedMachine, name, valueStdin, "")
}

func unsetEnvironmentVariable(command *cobra.Command, requestedMachine, name string) error {
	return unsetEnvironmentVariableForScope(command, "", requestedMachine, name)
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
	if len(value) > api.MaximumEnvironmentVariableValueBytes {
		clear(value)
		return nil, localArgumentError("environment variable value exceeds 32767 bytes")
	}
	if bytes.IndexByte(value, 0) >= 0 {
		clear(value)
		return nil, localArgumentError("environment variable value contains NUL")
	}
	if !utf8.Valid(value) {
		clear(value)
		return nil, localArgumentError("environment variable value must be valid UTF-8")
	}
	return value, nil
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
			return envCommandError(err, "ENV source keys changed. Unlock current keys or synchronize Team grants, then submit the intended edit again; no automatic overwrite was applied.")
		}
		return envCommandError(err, "ENV source changed. Read the current source and submit the intended edit again; no automatic overwrite was applied.")
	}
	if environmentFailureHasMarker(err, func(cause error) bool { _, ok := cause.(*environmentmanager.ScopePublicationPending); return ok }) {
		if rejected, ok := environmentAPIErrorForRecovery(err); ok && rejected.Code == "team_entitlement_required" {
			return envCommandError(err, "ENV source publication remains pending. Activate Team Billing, then run `pb env resume` to retry the exact staged operation.")
		}
		return envCommandError(err, "ENV source publication remains unconfirmed. Run `pb env resume` to retry the exact staged operation before another edit.")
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
		return envCommandError(err, fmt.Sprintf("Windows treats %s and %s as the same variable, so one scope delivered to a Windows machine cannot hold both. Nothing was changed; unset %s or choose another name.", nameConflict.Name, nameConflict.Existing, nameConflict.Existing))
	}
	switch {
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultPending) }):
		return envCommandError(err, "ENV vault publication is pending; run `pb env resume` before retrying")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultTeamGrantRequired) }):
		return envCommandError(err, "ENV team access needs a key grant; ask a surviving team member to regrant access, then run `pb env grants sync`")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return leaf == config.ErrSecretNotFound }):
		// The account's vault record is absent here: ENV was never set up or unlocked on this computer. Offline that
		// cannot be told from an account that uses ENV: unlocking needs Paperboat.
		if paperboatUnreachable(ctx) {
			return envCommandError(environmentmanager.ErrVaultNotSetUp, envNeedsOnlineMessage)
		}
		return envCommandError(environmentmanager.ErrVaultNotSetUp, envNotSetUpMessage)
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrNoRotationInProgress) }):
		return envCommandError(err, "No personal ENV key rotation is in progress; nothing was changed.")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultLocked) }):
		return envCommandError(err, "ENV vault is locked; run `pb env unlock` before changing variables")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultTeamTooLarge) }):
		return envCommandError(err, environmentmanager.ErrVaultTeamTooLarge.Error())
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultChanged) }):
		return envCommandError(err, "ENV vault changed; unlock the current vault and retry")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVariableNotConfigured) }):
		return envCommandError(err, "environment variable is not configured")
	case onlyEnvironmentFailureLeaves(err, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrAuthorityFork) }):
		return envCommandError(err, "encrypted ENV vault history conflicts with the server; unlock the current vault and retry")
	case onlyEnvironmentIntegrityFailure(err):
		return envCommandError(err, "encrypted ENV vault verification failed")
	}
	if apiErr, ok := environmentAPIErrorForRecovery(err); ok {
		// API mutations sanitize the server response before it reaches this
		// helper. Keep conflict recovery useful, but derive the text only from
		// the stable code so arbitrary server details can never be printed.
		switch apiErr.Code {
		case "version_conflict", "precondition_failed":
			return envCommandError(err, "environment variable scope changed; fetch it and retry")
		case "vault_conflict":
			return envCommandError(err, "ENV vault changed on the server; unlock the current vault and retry")
		case "vault_team_too_large":
			return envCommandError(err, environmentmanager.ErrVaultTeamTooLarge.Error())
		case "rotation_required":
			return envCommandError(err, "ENV key rotation is required; use `pb env rotate` for personal ENV or `pb env team rotate <team>` for team ENV before retrying")
		case "key_authorization_required":
			return envCommandError(err, "ENV recipient authorization is unavailable; run `pb env grants sync` and retry")
		case "team_entitlement_required":
			return envCommandError(err, "This ENV Team source requires an active Team subscription. Activate Team Billing, then retry the source operation or run `pb env resume` for a pending delivery.")
		case "record_capacity_exceeded":
			return envCommandError(err, "This ENV scope is full: it holds at most 128 variables and 256 KiB, or has used up its record identifiers. Nothing was changed; unset a variable or run `pb env rotate` to retire old identifiers, then submit the edit again.")
		case "forbidden":
			return envCommandError(err, "You do not have write access to this ENV source; nothing was changed. Ask a Team admin for write access, then submit the edit again.")
		case "operation_conflict":
			return envCommandError(err, "the ENV operation conflicts with an existing operation; run `pb env resume` before retrying")
		}
	}
	// A submitted value must not be retained in arbitrary transport or server
	// error text, even if it was escaped or embedded in structured details.
	return envCommandError(err, "environment variable update failed")
}

const envNeedsOnlineMessage = "ENV needs Paperboat online: this computer has no ENV vault yet and Paperboat is unreachable, so it cannot tell whether this account uses ENV. Nothing was changed; run it again once `pb status` shows Paperboat is reachable."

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

func environmentVariableScopeLabel(target environmentVariableTarget) string {
	if target.machineID == "" {
		return environmentVariableScopePersonal
	}
	if target.machineName == "" {
		return target.machineID
	}
	return target.machineName + " (" + target.machineID + ")"
}

func environmentVariableConfigured(items []api.EnvironmentVariable, name string) bool {
	_, ok := environmentVariableConfiguredName(items, name)
	return ok
}

func environmentVariableConfiguredName(items []api.EnvironmentVariable, name string) (string, bool) {
	for _, item := range items {
		if strings.EqualFold(item.Name, name) && item.Configured {
			return item.Name, true
		}
	}
	return "", false
}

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
			Subtitle: "Where should the variables apply?",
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

func environmentVariableScopePickerItems(machines []api.UserMachine) []selector.Item {
	return environmentVariableScopePickerItemsFor(machines, "personal")
}

func environmentVariableScopePickerItemsFor(machines []api.UserMachine, workspace string) []selector.Item {
	name, description, search := "All my machines", "Encrypted; automatic delivery to every machine you sign in on", "account personal global encrypted"
	if workspace != "personal" {
		name, description, search = "My values in Team "+workspace, "Private to you; override the team's shared values on your devices", workspace+" member private global encrypted"
	}
	items := []selector.Item{{ID: "workspace", Title: name, Description: description, Search: search}}
	deviceDescription := "Only this machine"
	if workspace != "personal" {
		items = append([]selector.Item{{ID: "team-global", Title: "Team: " + workspace + " (shared)", Description: "Shared with the team; delivered to authorized team devices", Search: workspace + " shared team global encrypted"}}, items...)
		deviceDescription = "Only this machine, private in Team " + workspace
	}
	for _, machine := range environmentVariableMachines(machines) {
		items = append(items, selector.Item{ID: machine.ID, Title: machine.Alias, Description: deviceDescription + "  ·  " + machineStatusSummary(machine), Search: machine.ID + " " + machine.Alias + " personal override"})
	}
	return items
}

func environmentVariableScopeActions(metadata vaultScopeMetadata, canEdit bool) []selector.Item {
	items := []selector.Item{{ID: "read-only", Title: "About this scope", Description: "You can read names only; values stay hidden"}}
	if canEdit {
		items = []selector.Item{{ID: "set", Title: "+ Add variable", Description: "Add or replace; the value is typed hidden", Search: "set add update", Action: true}}
	}
	for _, name := range metadata.Names {
		action := "show:"
		if canEdit {
			action = "unset:"
		}
		description := "encrypted · value hidden"
		if canEdit {
			description = "encrypted · select to remove"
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
		return vaultScopeTarget{kind: "team", owner: workspace, label: "shared Team global " + workspace}, nil
	}
	label := "Personal global"
	if workspace != "personal" {
		label = "my member global in Team " + workspace
	}
	if target.machineID != "" {
		label = "private device override " + environmentVariableScopeLabel(target) + " in " + workspace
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
			confirmed, err := prompt.Confirm(prompt.ConfirmOptions{Context: command.Context(), Title: "Initialize shared Team ENV?", Description: "Create encrypted shared values for this Team. Your private member and device scopes are separate.", Stdin: os.Stdin, Output: command.ErrOrStderr()})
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
			Subtitle: scope.label + "  ·  scope revision " + fmt.Sprint(metadata.Revision),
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
			if err := writeVaultScopeMetadataTable(command.ErrOrStderr(), metadata, scope.label); err != nil {
				return err
			}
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
			_, _ = fmt.Fprintf(command.ErrOrStderr(), "Set %s on %s (encrypted).\n", name, scope.label)
			continue
		}
		name := strings.TrimPrefix(selection.ID, "unset:")
		confirmed, confirmErr := prompt.Confirm(prompt.ConfirmOptions{Context: command.Context(), Title: "Unset " + name + "?", Description: "Remove this encrypted variable. Running processes retain their existing environment.", Stdin: os.Stdin, Output: command.ErrOrStderr()})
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
		_, _ = fmt.Fprintf(command.ErrOrStderr(), "Unset %s from %s (encrypted).\n", name, scope.label)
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
