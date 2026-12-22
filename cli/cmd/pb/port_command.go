package main

import (
	"fmt"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/spf13/cobra"
)

// portCobraCommand holds the machine's front desk; names for ports are Services (pb service publish).
func portCobraCommand() *cobra.Command {
	port := &cobra.Command{Use: "port", Short: "Set a machine's front desk", Long: `Choose where unnamed addresses of a machine go: its front desk, usually a reverse proxy.
Names for single ports are published as Services with pb service publish <machine> <port> --name <name>;
this group only holds the front-desk setting.`}
	port.AddCommand(frontDeskCommand())
	return port
}

// frontDeskCommand shows or sets where an unmatched <name>.<machine>.<domain> goes.
func frontDeskCommand() *cobra.Command {
	command := &cobra.Command{Use: "front-desk <machine> [<port> [http|https]]", Short: "Show or set where unnamed addresses of a machine go", Long: `A machine's front desk is the port where <name>.<machine>.<domain> goes when no
port has that name: a reverse proxy such as Coolify, Traefik or Caddy. The default is
port 80 over http. Machine managers set it; the scheme defaults to https for port 443.`,
		Example: "  pb port front-desk homelab\n  pb port front-desk homelab 443 https", Args: commandArgs(cobra.RangeArgs(1, 3)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			machine, err := resolveUserMachine(command.Context(), client, args[0])
			if err != nil {
				return friendlyCommandError(err)
			}
			var desk api.FrontDesk
			if len(args) == 1 {
				desk, err = client.GetFrontDesk(command.Context(), machine.ID)
			} else {
				in, parseErr := parseFrontDesk(args[1:])
				if parseErr != nil {
					return parseErr
				}
				desk, err = client.SetFrontDesk(command.Context(), machine.ID, in)
			}
			if err != nil {
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), desk)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "Front desk of %s: %s on port %d.\n", machine.Alias, desk.Scheme, desk.Port)
			return err
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func parseFrontDesk(args []string) (api.FrontDesk, error) {
	port, err := strconv.Atoi(args[0])
	if err != nil || port < 1 || port > 65535 {
		return api.FrontDesk{}, localArgumentError("the port must be a number from 1 to 65535")
	}
	desk := api.FrontDesk{Port: port, Scheme: "http"}
	if port == 443 {
		desk.Scheme = "https"
	}
	if len(args) == 2 {
		if args[1] != "http" && args[1] != "https" {
			return api.FrontDesk{}, localArgumentError("the scheme is http or https")
		}
		desk.Scheme = args[1]
	}
	return desk, nil
}
