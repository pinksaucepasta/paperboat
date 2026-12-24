package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/installline"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/spf13/cobra"
)

func machineEnrollmentCommand() *cobra.Command {
	command := &cobra.Command{Use: "add", Short: "Print Linux/macOS and Windows machine enrollment commands", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, args []string) error {
		ctx := actionContext(command, args)
		name, _ := command.Flags().GetString("name")
		if strings.TrimSpace(name) != "" {
			name = machinename.Sanitize(name) // like Tailscale: "Zoë's Mac" becomes zoes-mac
		}
		// machine add is workspace-independent, so the flag is read here: the token is for the workspace the user named.
		workspace := ""
		if explicitWorkspaceSelection(command) {
			var err error
			if workspace, err = resolveWorkspaceInvocation(command); err != nil {
				return err
			}
		}
		client, err := backendClient(ctx)
		if err != nil {
			return err
		}
		discovery, err := client.ClientConfiguration(ctx.Context)
		if err != nil {
			return friendlyCommandError(err)
		}
		base, err := installerBase(discovery)
		if err != nil {
			return err
		}
		selection, err := installerVariables(discovery)
		if err != nil {
			return err
		}
		enrollment, err := client.StartMachineEnrollmentIn(ctx.Context, newIdempotencyKey(), workspace)
		if err != nil {
			return friendlyCommandError(err)
		}
		if !installline.Token(enrollment.BootstrapToken) {
			return cancelEnrollmentCommands(ctx.Context, client, errors.New("the server gave a token that is not safe in a command; ask the server operator to check the server"), enrollment)
		}
		// One token for every platform; it goes in the environment of the installer, never in a URL or an argument.
		variables := append(selection, enrollmentVariables(enrollment.BootstrapToken, name)...)
		linuxCommand := posixInstallCommand(base, variables...)
		windowsCommand := windowsInstallCommand(base, variables...)
		asJSON, _ := command.Flags().GetBool("json")
		if asJSON {
			err = writeCLIJSON(command.OutOrStdout(), map[string]any{"expires_at": enrollment.ExpiresAt, "linux_macos_command": linuxCommand, "windows_command": windowsCommand})
		} else {
			_, err = fmt.Fprintf(command.OutOrStdout(), "Linux/macOS:\n%s\n\nWindows (PowerShell):\n%s\n", linuxCommand, windowsCommand)
		}
		if err != nil {
			return cancelEnrollmentCommands(ctx.Context, client, err, enrollment)
		}
		return nil
	}}
	command.Flags().String("name", "", "optional machine hostname")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func cancelEnrollmentCommands(ctx context.Context, client *api.Client, primary error, enrollments ...api.MachineEnrollmentStart) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	failures := []error{primary}
	for _, enrollment := range enrollments {
		if err := client.CancelMachineEnrollment(cleanup, enrollment.ID, newIdempotencyKey()); err != nil {
			failures = append(failures, err)
		}
	}
	return fmt.Errorf("machine enrollment commands could not be completed; unused enrollment cancellation attempted: %w", errors.Join(failures...))
}
