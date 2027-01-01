package main

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/spf13/cobra"
)

type envHostRefreshFailure struct {
	cause              error
	sourceChanged      bool
	completed          int
	publicationPending bool
	operationCompleted bool
}

func (e *envHostRefreshFailure) Unwrap() error { return e.cause }
func (e *envHostRefreshFailure) Error() string {
	prefix := "Some machines could not be given the variables. "
	if e.operationCompleted {
		prefix = "Done, but some machines still have to be given the variables. "
	}
	if e.sourceChanged {
		prefix = "The change is saved, but some machines still have to be given it. "
	}
	if e.publicationPending && !e.sourceChanged {
		prefix = "Some machines still have to be given the variables. "
	}
	return prefix + e.recovery()
}
func (e *envHostRefreshFailure) recovery() string {
	if onlyEnvironmentFailureUnderMarker(e.cause, func(cause error) bool {
		conflict, ok := cause.(*environmentmanager.LayerRefreshConflict)
		return ok && conflict.RotationRequired
	}) {
		return "Replace the key first (pb env rotate, or pb env team rotate <team>), then run pb env unlock."
	}
	if rejected, ok := environmentAPIErrorForRecovery(e.cause); ok {
		if rejected.Code == "team_entitlement_required" {
			return "Activate Team Billing for the selected Team source, then run `pb env resume`."
		}
		if rejected.Status == 401 {
			return "Sign in again to the same account with `pb login`, then run `pb env resume`."
		}
		if rejected.Status == 403 {
			return "Restore the required recipient and source permissions for this account, then run `pb env resume`. No machine gained access."
		}
	}
	switch {
	case onlyEnvironmentFailureLeaves(e.cause, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultLocked) }), onlyEnvironmentFailureLeaves(e.cause, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultChanged) }):
		return "Run `pb env unlock` to refresh authorized workspace layers."
	case onlyEnvironmentFailureLeaves(e.cause, func(leaf error) bool { return errors.Is(leaf, environmentmanager.ErrVaultTeamGrantRequired) }):
		return "Run `pb env grants sync`, then retry `pb env resume`."
	default:
		return "Run `pb env resume` to retry any staged publication exactly and refresh authorized workspace layers."
	}
}
func refreshENVLayers(command *cobra.Command, manager environmentmanager.PasswordVault, sourceChanged bool) error {
	completed, err := manager.ReconcileLayers(command.Context())
	if err != nil {
		pending := environmentFailureHasMarker(err, func(cause error) bool {
			_, ok := cause.(*environmentmanager.LayerPublicationPending)
			return ok
		})
		return &envHostRefreshFailure{cause: err, sourceChanged: sourceChanged, completed: completed, publicationPending: pending, operationCompleted: true}
	}
	return nil
}

// envDeliverCommand is what the pb service runs when the account's machines changed. It has no terminal, so it can ask
// nothing: while the variables are locked it does nothing.
func envDeliverCommand() *cobra.Command {
	return &cobra.Command{Use: "__deliver", Hidden: true, Args: commandArgs(cobra.NoArgs), SilenceUsage: true, SilenceErrors: true,
		RunE: func(command *cobra.Command, _ []string) error {
			manager, err := envDependenciesOf(command.Context()).passwordVault(command)
			if errors.Is(err, config.ErrNoCredentials) {
				return nil
			}
			if err != nil {
				return err
			}
			return deliverMissingENV(command.Context(), manager)
		}}
}

func deliverMissingENV(ctx context.Context, manager environmentmanager.PasswordVault) error {
	_, err := manager.DeliverMissing(ctx)
	if errors.Is(err, environmentmanager.ErrVaultLocked) || errors.Is(err, environmentmanager.ErrVaultPending) || errors.Is(err, environmentmanager.ErrVaultChanged) {
		return nil // for the person to unlock or resume, which gives the machines their keys too
	}
	return err
}

// serviceCannotOpenENV: the keys are in the desktop's keyring, which the pb service on Linux has no session for.
func serviceCannotOpenENV(manager environmentmanager.PasswordVault) bool {
	_, keyring := manager.Store.Secrets.(config.KeyringStore)
	return keyring && runtime.GOOS == "linux"
}

// deliverENVForService gives new machines their keys from a command that opened the variables, where the service cannot.
// The command did what was asked, so a failure is only logged.
func deliverENVForService(ctx context.Context, manager environmentmanager.PasswordVault) {
	if !serviceCannotOpenENV(manager) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := deliverMissingENV(ctx, manager); err != nil {
		diagnosticlog.TryWarn("new machines were not given the variables", "error", err)
	}
}

// changeENVRecordScope sets the names (or, deleted, removes them) and gives the key to the machines that still lack it.
// Ordinary edits only reconcile missing key grants for their exact source.
// Existing grants remain valid across record revisions.
func changeENVRecordScope(ctx context.Context, client *api.Client, manager environmentmanager.PasswordVault, target vaultScopeTarget, values map[string][]byte, deleted bool) error {
	var windowsErr error
	manager.WindowsNames = func(ctx context.Context) (windows bool, err error) {
		windows, windowsErr = scopeReachesWindows(ctx, client, target)
		return windows, windowsErr
	}
	saved, completed, err := manager.ChangeAndDeliver(ctx, target.kind, target.owner, target.machine, values, deleted)
	if err == nil {
		deliverENVForService(ctx, manager)
		return nil
	}
	if !saved {
		if windowsErr != nil {
			return windowsErr
		}
		return safeEnvironmentVariableCommandError(ctx, err)
	}
	pending := environmentFailureHasMarker(err, func(cause error) bool { _, ok := cause.(*environmentmanager.LayerPublicationPending); return ok })
	return &envHostRefreshFailure{cause: err, sourceChanged: true, completed: completed, publicationPending: pending, operationCompleted: true}
}

// envCommandFailure exposes only local, command-owned recovery text. The cause
// remains available for typed recovery and diagnostics, never public formatting.
type envCommandFailure struct {
	cause   error
	message string
}

func (e *envCommandFailure) Error() string { return e.message }
func (e *envCommandFailure) Unwrap() error { return e.cause }
func envCommandError(cause error, message string) error {
	return &envCommandFailure{cause: cause, message: message}
}
