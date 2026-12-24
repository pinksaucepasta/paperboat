package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/installline"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/spf13/cobra"
)

func machineEnrollmentCommand() *cobra.Command {
	command := &cobra.Command{Use: "add", Short: "Add another machine: print its install command and wait for it to join", Args: commandArgs(cobra.NoArgs), RunE: func(command *cobra.Command, args []string) error {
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
		// A script or agent runs the printed command itself, so only a person at a terminal is kept waiting.
		if !canAsk(command) {
			return nil
		}
		return awaitMachineJoin(ctx.Context, command.ErrOrStderr(), client, enrollment)
	}}
	command.Flags().String("name", "", "optional machine hostname")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// machineJoinPoll is the pause between two looks at an enrollment; tests shorten it.
var machineJoinPoll = 2 * time.Second

// awaitMachineJoin waits until the printed command has added its machine, or cannot any more. Interrupting it leaves the
// command valid.
func awaitMachineJoin(ctx context.Context, out io.Writer, client *api.Client, enrollment api.MachineEnrollmentStart) error {
	until := enrollment.ExpiresAt.Local().Format("15:04")
	fmt.Fprintf(out, "\nWaiting for the machine to join. Ctrl+C stops waiting; the command works until %s.\n", until)
	approval := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(machineJoinPoll):
		}
		current, err := client.MachineEnrollment(ctx, enrollment.ID)
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != http.StatusTooManyRequests {
			return friendlyCommandError(err)
		}
		if err != nil {
			// A passing failure: look again until the command has expired.
			if serverclock.Now().After(enrollment.ExpiresAt) {
				return friendlyCommandError(err)
			}
			continue
		}
		name := firstNonEmpty(current.RequestedAlias, current.MachineID, "The machine")
		switch current.State {
		case "ready":
			_, err := fmt.Fprintf(out, "%s joined. Connect with: pb connect %s\n", name, name)
			return err
		case "awaiting_approval":
			if !approval {
				approval = true
				fmt.Fprintf(out, "%s is waiting for an owner or admin of the team to accept it.\n", name)
			}
		case "failed_retryable":
			if current.FailureCode == "machine_limit_reached" {
				return machineJoinFailure("The machine was not added: the plan's machine limit is reached.")
			}
			return machineJoinFailure("The machine was not added. Run pb machine add again for a new command.")
		case "expired", "cancelled", "denied", "revoked", "deleted":
			return machineJoinFailure("The machine was not added (" + current.State + "). Run pb machine add again for a new command.")
		}
	}
}

func machineJoinFailure(message string) error {
	return usageError{err: errors.New("machine not added"), publicMessage: message, refusal: true}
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
