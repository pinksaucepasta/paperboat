package main

import (
	"context"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/spf13/cobra"
)

// rootUninstall is the removal the root CLI runs after paperboatd's OpUninstall stopped both children and the machine
// guard, or when the service is already down (Fable D15): hostinstall.Uninstall from P5 (Unix) and P6 (Windows),
// after the guard's purge.
func rootUninstall(command *cobra.Command) error {
	return uninstallGuardFirst(command.Context(), purgeMachineGuard, hostinstall.Uninstall)
}

// machineguardPurge is machineguard.Purge; tests replace it.
var machineguardPurge = machineguard.Purge

// purgeMachineGuard is machineguard.Purge. A user-mode guard (a container run with --user)
// changed nothing outside its own state directory, which the uninstall removes.
func purgeMachineGuard(ctx context.Context) error {
	if usermode.Enabled() {
		return nil
	}
	return machineguardPurge(ctx)
}

// uninstallGuardFirst purges the machine guard (its firewall rules, browser trust, proxy setting and state) before
// the installation goes: on macOS and Windows the guard's state, which records what to undo, is inside the state
// directory uninstall removes. A failed purge keeps everything, so running pb uninstall again retries it.
func uninstallGuardFirst(ctx context.Context, purge, uninstall func(context.Context) error) error {
	if err := purge(ctx); err != nil {
		return guardPurgeFailure{err}
	}
	return uninstall(ctx)
}

// guardPurgeFailure is a failed machine guard purge: its state was kept for the retry and nothing else was removed
// (purgeIncompleteDetail says so). The report names the guard's failing step (machine_guard_<step>, from the guard's
// PurgeStep; machine_guard when it names none) and never its text; the user sees the cause.
type guardPurgeFailure struct{ cause error }

func (e guardPurgeFailure) Error() string {
	return "removing the machine guard failed, so nothing else was removed; fix the cause below and run pb uninstall again: " + e.cause.Error()
}
func (e guardPurgeFailure) Unwrap() error { return e.cause }
func (e guardPurgeFailure) DiagnosticStage() string {
	var step interface{ PurgeStep() string }
	if errors.As(e.cause, &step) && step.PurgeStep() != "" {
		return "machine_guard_" + step.PurgeStep()
	}
	return "machine_guard"
}
func (e guardPurgeFailure) DiagnosticCode() string { return "purge_" + e.DiagnosticStage() + "_failed" }
