package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// knownMachines is the selected workspace's computers as the running service last read them. Names and access reach it
// by event within seconds; a machine that vanished without a goodbye can stay online in it for some minutes, so it is
// shown as current only until the server answers. reachable is false while the service cannot read Paperboat. ok is
// false when the service cannot answer for the workspace, or lists nothing (yet).
func knownMachines(ctx context.Context) (machines []api.UserMachine, reachable, ok bool) {
	snapshot, err := hostDependenciesOf(ctx).warmSnapshot(ctx)
	if err != nil {
		return nil, false, false
	}
	selected, local := workspaceSnapshotMachines(ctx, snapshot.Machines)
	if !local || len(selected) == 0 {
		return nil, false, false
	}
	machines = make([]api.UserMachine, 0, len(selected))
	for _, status := range selected {
		machines = append(machines, knownMachine(status))
	}
	reachable = true
	for _, item := range snapshot.Health {
		switch item.Code {
		case "control_plane_unavailable", maintenance.Code, "network_down", "machine_list_unavailable":
			reachable = false
		}
	}
	return machines, reachable, true
}

// knownMachine is one entry of the service's copy as the lists and menus take a machine.
func knownMachine(status localapi.MachineStatus) api.UserMachine {
	machine := api.UserMachine{
		ID: status.ID, EnvironmentID: status.EnvironmentID, WorkspaceRoot: status.WorkspaceRoot, Alias: status.Alias,
		Ownership: status.Ownership, OwnerAccount: status.OwnerAccount, OwnerTeamID: status.OwnerTeamID, Tags: status.Tags,
		Platform: status.Platform, State: status.State, Online: status.RuntimeState == "ready",
		Permissions: status.Permissions, CanManage: status.CanManage, CanMaintain: status.CanMaintain, InstallationGeneration: int64(status.Generation),
		SSHUser: status.SSHUser, SSHPort: status.SSHPort, SSHHostKeys: status.SSHHostKeys,
	}
	machine.Availability.DesiredMode = status.AvailabilityMode
	machine.Capabilities.TerminalHost = knownCapability(status.TerminalReadiness)
	machine.Capabilities.FileReceive = knownCapability(status.TransferReadiness)
	machine.Capabilities.TunnelHost = knownCapability(status.LeaseReadiness)
	machine.Capabilities.EnvironmentInjection.Configured = status.EnvironmentInjection
	return machine
}

func knownCapability(readiness string) api.MachineCapability {
	return api.MachineCapability{Configured: readiness == "ready" || readiness == "degraded", Observed: readiness == "ready"}
}
