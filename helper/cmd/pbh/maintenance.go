package main

import (
	"context"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/spf13/cobra"
)

func maintenanceCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "maintenance <on|off|status>",
		Short: "Maintenance on, off or status: nothing works for users while it is on",
		Long: `Switch maintenance on or off, or show it. While it is on nothing works for users, and the console, pb and tunnels say
why; it never ends by itself. When the database does not answer, on works for the server of this machine alone and says so. Run it on
the machine of the server. Needs root (it re-runs itself with sudo).`,
		Example: `  pbh maintenance on --text "We move to a new machine." --until 2h
  pbh maintenance off`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 || args[0] != "on" && args[0] != "off" && args[0] != "status" {
				return usage("use pbh maintenance on, off or status")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			text, _ := cmd.Flags().GetString("text")
			until, _ := cmd.Flags().GetString("until")
			dir, _ := cmd.Flags().GetString("state-dir")
			return maintenanceCommand(cmd.Context(), args[0], maintenanceOptions{text: text, until: until, dir: dir}, cmd.OutOrStdout())
		},
	}
	command.Flags().String("text", "", "with on: what people read, at most 500 characters")
	command.Flags().String("until", "", "with on: when you expect it to be over, a duration such as 2h or a time such as 2026-05-01T18:00:00Z")
	command.Flags().String("state-dir", defaultState, "installation state directory")
	return command
}

type maintenanceOptions struct {
	text, until, dir string
}

// maintenanceCommand is `pbh maintenance on|off|status`: the server program does it, also when no server runs.
func maintenanceCommand(ctx context.Context, action string, o maintenanceOptions, out io.Writer) error {
	if action != "on" && (o.text != "" || o.until != "") {
		return usage("use pbh maintenance on [--text TEXT] [--until 2h], off or status")
	}
	if os.Geteuid() != 0 && o.dir == defaultState {
		return elevatedHere(ctx, out)
	}
	if !containers.ServerInstalled(o.dir) {
		return commandError("the server does not run on this machine; run pbh maintenance where it does")
	}
	command := []string{action}
	if o.text != "" {
		command = append(command, "-text", o.text)
	}
	if o.until != "" {
		command = append(command, "-until", o.until)
	}
	if err := containers.Maintenance(ctx, o.dir, command, out, os.Stderr); err != nil {
		return withMessage("the server program did not do it; its reason stands above", err)
	}
	return nil
}
