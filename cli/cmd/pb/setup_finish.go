package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/spf13/cobra"
)

// finishMachineSetup reports the enrollment committed by bootstrap.
func finishMachineSetup(command *cobra.Command, client *api.Client, identityStore *identity.Store, machineID, inboxPath string, jsonOutput bool) error {
	machine, err := doctorUserMachine(command.Context(), client, machineID)
	if err != nil {
		return setupFailure(fmt.Errorf("verify machine readiness: %w", err))
	}
	registration, err := identityStore.Registration()
	if err != nil {
		return setupFailure(fmt.Errorf("read completed machine registration: %w", err))
	}
	registration.InstallationGeneration, registration.UpdatedAt = machine.InstallationGeneration, time.Now().UTC()
	if err := identityStore.SaveRegistration(registration); err != nil {
		return setupFailure(fmt.Errorf("save machine registration: %w", err))
	}

	if err := exportSetupRecoveryKey(command); err != nil {
		return setupFailure(err)
	}
	warnings := installedTrustWarnings(command.Context(), command.ErrOrStderr(), true)
	trustPending := len(warnings) > 0
	warnings = append(warnings, managedSSHInstallWarnings()...)
	if jsonOutput {
		recoveryOutput, _ := command.Flags().GetString("recovery-output")
		result := map[string]any{"machine": machine, "inbox_path": inboxPath, "recovery_output": strings.TrimSpace(recoveryOutput)}
		if trustPending {
			result["browser_https"] = "trust_pending"
		}
		if len(warnings) > 0 {
			result["warnings"] = warnings
		}
		return writeCLIJSON(command.OutOrStdout(), result)
	}
	fmt.Fprintf(command.OutOrStdout(), "Set up %s (%s)\n", machine.Alias, machine.ID)
	for _, warning := range warnings {
		fmt.Fprintln(command.ErrOrStderr(), warning)
	}
	return nil
}
