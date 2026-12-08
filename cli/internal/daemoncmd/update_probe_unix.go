//go:build darwin || linux

package daemoncmd

import (
	"context"
	"encoding/json"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/spf13/cobra"
)

func init() { platformUpdateProbeCommand = updateProbeCommand }

func updateProbeCommand() *cobra.Command {
	var restart, connections, holdCustody bool
	command := &cobra.Command{Use: "__update-probe", Hidden: true, Args: cobra.NoArgs, RunE: func(command *cobra.Command, _ []string) error {
		if restart {
			return localdaemon.RestartCurrentUserForUpdate(command.Context())
		}
		if holdCustody {
			return localdaemon.HoldVaultCustodyForUpdate(command.Context(), command.InOrStdin(), command.OutOrStdout())
		}
		if connections {
			open, err := localdaemon.OpenConnectionsCurrentUser(command.Context())
			if err != nil {
				return err
			}
			return json.NewEncoder(command.OutOrStdout()).Encode(open)
		}
		probe, err := localdaemon.ProbeCurrentUserForUpdate(command.Context())
		if err != nil {
			return err
		}
		probe.UpdaterVersion, err = updateProbeUpdaterVersion(command.Context(), runtime.GOOS, readUpdateProbeUpdaterVersion)
		if err != nil {
			return err
		}
		return json.NewEncoder(command.OutOrStdout()).Encode(probe)
	}}
	command.Flags().BoolVar(&restart, "restart", false, "restart the enrolled user's daemon")
	command.Flags().BoolVar(&holdCustody, "hold-custody", false, "hold the enrolled user's unlocked vaults while the updater stops and starts the daemon")
	command.Flags().BoolVar(&connections, "connections", false, "report the SSH and forward connections the enrolled user's daemon carries")
	return command
}

func updateProbeUpdaterVersion(ctx context.Context, platform string, read func(context.Context, string) (string, error)) (string, error) {
	layout, err := service.DefaultLayout(platform)
	if err != nil {
		return "", err
	}
	return read(ctx, layout.UpdaterSocket)
}

func readUpdateProbeUpdaterVersion(ctx context.Context, socket string) (string, error) {
	client, err := updated.NewClient(socket, time.Second)
	if err != nil {
		return "", err
	}
	status, err := client.Status(ctx)
	if err != nil {
		return "", err
	}
	return status.UpdaterVersion, nil
}
