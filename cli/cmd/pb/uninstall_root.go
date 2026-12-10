package main

import (
	"context"
	"fmt"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/spf13/cobra"
)

// rootUninstall is the removal the root CLI runs after paperboatd's OpUninstall stopped both children and the machine
// guard, or when the service is already down (Fable D15): hostinstall.Uninstall from P5 (Unix) and P6 (Windows),
// after the guard's purge.
var rootUninstall = func(command *cobra.Command) ([]string, error) {
	return nil, uninstallGuardFirst(command.Context(), purgeMachineGuard, hostinstall.Uninstall)
}

// purgeMachineGuard is machineguard.Purge. A user-mode paperboatd (a container run with --user) never ran a guard.
func purgeMachineGuard(ctx context.Context) error {
	if usermode.Enabled() {
		return nil
	}
	return machineguard.Purge(ctx)
}

// uninstallGuardFirst purges the machine guard (its firewall rules, browser trust, proxy setting and state) before
// the installation goes: on macOS and Windows the guard's state, which records what to undo, is inside the state
// directory uninstall removes. A failed purge keeps everything, so running pb uninstall again retries it.
func uninstallGuardFirst(ctx context.Context, purge, uninstall func(context.Context) error) error {
	if err := purge(ctx); err != nil {
		return fmt.Errorf("removing the machine guard failed, so nothing else was removed; fix the cause below and run pb uninstall again: %w", err)
	}
	return uninstall(ctx)
}
