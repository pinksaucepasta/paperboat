package main

import (
	"encoding/json"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/spf13/cobra"
)

func statusCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "status [machine]",
		Short: "Show whether this computer or a machine is online",
		Args:  commandArgs(cobra.MaximumNArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			client, snapshot, err := localDaemonSnapshot(command, installDependenciesOf(command.Context()).installService)
			if err != nil {
				return fmt.Errorf("read local Paperboat status: %w", explainNoLocalService(configPathFlag(command), err))
			}
			// Signed out (revoked, or never added): say so like every other command, with the sign-in step.
			if snapshot.DaemonState == "awaiting_enrollment" {
				return api.ErrUnauthenticated
			}
			if notice := machineSignInNotice(command.Context()); notice != "" {
				fmt.Fprintln(command.ErrOrStderr(), notice)
			}
			writeMachineServicesNotice(command.ErrOrStderr())
			writeOlderServerNotice(command)
			for _, warning := range installedTrustWarnings(command.Context(), command.ErrOrStderr(), false) {
				fmt.Fprintln(command.ErrOrStderr(), warning)
			}
			selected, local := workspaceSnapshotMachines(command.Context(), snapshot.Machines)
			if !local {
				if selected, err = serverWorkspaceStatusMachines(command, args, snapshot.Machines); err != nil {
					return err
				}
			}
			snapshot.Machines = selected
			if len(args) == 1 {
				machine, err := selectStatusMachine(snapshot.Machines, bareMachineName(command.Context(), nil, args[0]))
				if err != nil {
					return err
				}
				refreshSSHReadiness(&machine, func() error { return sshServerAnswers(command.Context(), command, machine) })
				snapshot.Machines = []localapi.MachineStatus{machine}
			}
			jsonOutput, _ := command.Flags().GetBool("json")
			if jsonOutput {
				var drops *procdiag.Report
				// Best effort: an older daemon has no counts, and status is printed without them.
				if report, dropsErr := client.ReportingDrops(command.Context()); dropsErr == nil {
					drops = &report
				}
				return writeStatusJSON(command.OutOrStdout(), snapshot, drops)
			}
			writeStatus(command.OutOrStdout(), snapshot, len(args) == 1)
			writeExitNodeLine(command.Context(), command.OutOrStdout(), snapshot.Account)
			writeTelemetryLine(command.OutOrStdout())
			writeRouteLine(command.OutOrStdout())
			writeReportRefusal(command.Context(), command.OutOrStdout())
			return nil
		},
	}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// statusJSON is the snapshot as `pb status --json` prints it. The daemon's snapshot names the home relay by
// node id (its renewals need it); users see regions only, so the shallower home_relay field hides the embedded one.
type statusJSON struct {
	localapi.Snapshot
	HomeRelay *homeRelayRegion `json:"home_relay,omitempty"`
	// ReportingDrops counts, per running service and since it started, what was never delivered to error reporting.
	ReportingDrops *procdiag.Report `json:"reporting_drops,omitempty"`
	// Route is the rollout route this machine's requests carry (pb config set route), absent by default.
	Route string `json:"route,omitempty"`
}

type homeRelayRegion struct {
	Region string `json:"region,omitempty"`
}

func writeStatusJSON(output io.Writer, snapshot localapi.Snapshot, drops *procdiag.Report) error {
	route, _ := httptransport.CurrentRoute()
	view := statusJSON{Snapshot: snapshot, ReportingDrops: drops, Route: route}
	if snapshot.HomeRelay != nil {
		view.HomeRelay = &homeRelayRegion{Region: snapshot.HomeRelay.Region}
	}
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(view)
}

// serverWorkspaceStatusMachines keeps the snapshot machines the server lists for a team workspace.
func serverWorkspaceStatusMachines(command *cobra.Command, args []string, machines []localapi.MachineStatus) ([]localapi.MachineStatus, error) {
	client, err := backendClient(actionContext(command, args))
	if err != nil {
		return nil, err
	}
	listed, err := client.ListUserMachines(command.Context())
	if err != nil {
		return nil, fmt.Errorf("read machines for the selected workspace: %w", friendlyCommandError(err))
	}
	aliases := make(map[string]string, len(listed))
	for _, machine := range listed {
		aliases[machine.ID] = machine.Alias
	}
	selected := make([]localapi.MachineStatus, 0, len(listed))
	for _, machine := range machines {
		if alias, allowed := aliases[machine.ID]; allowed {
			machine.Alias = alias
			selected = append(selected, machine)
		}
	}
	return selected, nil
}
