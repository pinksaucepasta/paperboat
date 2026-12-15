package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// exitCobraCommand is the pb exit group; offer and stop are here, use/off/status are added by the exit-node client commands.
func exitCobraCommand() *cobra.Command {
	exit := &cobra.Command{Use: "exit", Short: "Offer a machine as an exit node and choose one to use", Long: `An exit node is a machine whose network other people's browsers and proxy-aware apps
can leave through. Machine managers offer a machine; the policy action exit_node says who
may use it (by default only the machine's owner). It applies to browsers and apps that use
the Paperboat proxy; it is not a VPN and does not carry all of this computer's traffic.`}
	exit.AddCommand(exitOfferCommand(true), exitOfferCommand(false))
	return exit
}

func exitOfferCommand(offer bool) *cobra.Command {
	use, short, done := "stop <machine>", "Stop offering a machine as an exit node", "is no longer offered as an exit node"
	if offer {
		use, short, done = "offer <machine>", "Offer a machine as an exit node", "is offered as an exit node"
	}
	long := `Machine managers only. The machine must be online for the offer to take effect. Who may use it is decided by the exit_node policy action; the machine's owner may always use it.`
	if !offer {
		long = `Machine managers only. Withdraw the machine's offer as an exit node: everyone who was using it as
their exit node leaves it at once and goes back to their normal network. The machine itself is not touched, and you can offer it again later.`
	}
	command := &cobra.Command{Use: use, Short: short, Long: long, Example: "  pb exit " + strings.Fields(use)[0] + " homelab",
		Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			machine, err := resolveUserMachine(command.Context(), client, args[0])
			if err != nil {
				return friendlyCommandError(err)
			}
			if err := client.SetExitOffer(command.Context(), machine.ID, offer); err != nil {
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), map[string]any{"machine": machine.Alias, "offered": offer})
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "%s %s.\n", machine.Alias, done)
			return err
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}
