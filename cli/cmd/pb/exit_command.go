package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/spf13/cobra"
)

// exitCobraCommand is the one `pb exit` parent: use/off/status pick this computer's exit node; offer/stop
// (machine managers) say which machines may be one. Prior art: tailscale cmd/tailscale/cli/exitnode.go.
func exitCobraCommand() *cobra.Command {
	exit := &cobra.Command{Use: "exit", Short: "Send browser traffic through one of your machines", Long: `Use a machine as an exit node: browsers and proxy-aware apps on this computer then reach
the internet through that machine, through Paperboat's local proxy. Other apps keep using
your own network, and this is not a kill switch: when the exit node is offline nothing goes
through it. Machine managers offer a machine; the policy action exit_node decides who may
use it (its owner always may).`, Args: commandArgs(cobra.NoArgs)}
	exit.AddCommand(exitUseCommand(), exitOffCommand(), exitStatusCommand(), exitOfferCommand(true), exitOfferCommand(false))
	return exit
}

func exitUseCommand() *cobra.Command {
	command := &cobra.Command{Use: "use <machine>", Short: "Send browser traffic through a machine", Long: `Send this computer's browser and proxy-aware app traffic through <machine>. The machine
must be offered as an exit node and the policy must allow you the action exit_node on it.
Addresses on your own network, private ranges and Paperboat's own names never go through
it. The choice is kept for this OS user until pb exit off; the local proxy picks it up within
a few seconds.`, Example: "  pb exit use homelab", Args: commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			machine, err := resolveUserMachine(command.Context(), client, args[0])
			if err != nil {
				return friendlyCommandError(err)
			}
			allowed, err := exitNodeAllowed(command.Context(), client, machine.ID)
			if err != nil {
				return err
			}
			if !allowed {
				message := fmt.Sprintf("%s is not an exit node you may use. Its managers offer it with `pb exit offer %s`, and the policy action exit_node decides who may use it: the machine's owner always may, and workspace owners and admins allow others with `pb policy`.", machine.Alias, machine.Alias)
				return usageError{err: errors.New(message), publicMessage: message, refusal: true}
			}
			path, err := exitSelectionPath(command.Context())
			if err != nil {
				return err
			}
			selection := exitnode.Selection{MachineID: machine.ID, Alias: machine.Alias, SelectedAt: time.Now().UTC()}
			if err := exitnode.Save(path, selection); err != nil {
				return err
			}
			return writeExitStatus(command, exitnode.Evaluate(selection, true, true, machine.Online))
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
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

func exitOffCommand() *cobra.Command {
	command := &cobra.Command{Use: "off", Short: "Stop sending browser traffic through an exit node", Long: `Stop using the exit node on this computer: within a few seconds the local proxy stops
sending anything to it, and browsers and proxy-aware apps go back to your own network.
Running it when no exit node is in use changes nothing and still succeeds.`, Args: commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, args []string) error {
			path, err := exitSelectionPath(command.Context())
			if err != nil {
				return err
			}
			if _, err := exitnode.Clear(path); err != nil {
				return err
			}
			return writeExitStatus(command, exitnode.Evaluate(exitnode.Selection{}, false, false, false))
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func exitStatusCommand() *cobra.Command {
	command := &cobra.Command{Use: "status", Short: "Show whether traffic goes through an exit node", Long: `Show the exit node this computer uses and whether anything goes through it now. An exit
node that went offline, or that the policy no longer allows you, carries nothing: your apps
then use your own network, and the status says so. Only browsers and proxy-aware apps ever
go through an exit node.`, Args: commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, args []string) error {
			status, err := exitNodeStatus(command, args)
			if err != nil {
				return err
			}
			return writeExitStatus(command, status)
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// exitNodeStatus evaluates this OS user's selection against what the server says now.
func exitNodeStatus(command *cobra.Command, args []string) (exitnode.Status, error) {
	path, err := exitSelectionPath(command.Context())
	if err != nil {
		return exitnode.Status{}, err
	}
	selection, selected, err := exitnode.Load(path)
	if err != nil || !selected {
		return exitnode.Evaluate(selection, false, false, false), err
	}
	client, err := backendClient(actionContext(command, args))
	if err != nil {
		return exitnode.Status{}, err
	}
	allowed, err := exitNodeAllowed(command.Context(), client, selection.MachineID)
	if err != nil || !allowed {
		return exitnode.Evaluate(selection, true, false, false), err
	}
	machine, err := client.GetUserMachine(command.Context(), selection.MachineID)
	if err != nil {
		return exitnode.Status{}, fmt.Errorf("read exit node %s: %w", selection.Alias, err)
	}
	return exitnode.Evaluate(selection, true, true, machine.Online), nil
}

// exitNodeAllowed is the viewer snapshot's answer: the machine is offered and the policy allows this user exit_node.
func exitNodeAllowed(ctx context.Context, client *api.Client, machineID string) (bool, error) {
	items, err := client.MachineServices(ctx)
	if err != nil {
		return false, fmt.Errorf("read which exit nodes you may use: %w", err)
	}
	for _, item := range items {
		if item.MachineID == machineID {
			return item.ExitNode, nil
		}
	}
	return false, nil
}

func exitSelectionPath(ctx context.Context) (string, error) {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return "", fmt.Errorf("find this computer's Paperboat state folder: %w", err)
	}
	return exitnode.Path(paths.StateRoot), nil
}

func writeExitStatus(command *cobra.Command, status exitnode.Status) error {
	if wantsJSON(command) {
		return writeJSON(command.OutOrStdout(), status)
	}
	_, err := fmt.Fprintln(command.OutOrStdout(), status.Line)
	return err
}

// doctorExitNodeProbe is pb doctor's exit node line; it is listed only while an exit node is selected.
func doctorExitNodeProbe(command *cobra.Command) []doctorpkg.Probe {
	path, err := exitSelectionPath(command.Context())
	if err != nil {
		return nil
	}
	if _, selected, err := exitnode.Load(path); !selected && err == nil {
		return nil
	}
	return []doctorpkg.Probe{{Code: "exit_node", Run: func(context.Context) doctorpkg.Check {
		return doctorExitNodeCheck(exitNodeStatus(command, nil))
	}}}
}

func doctorExitNodeCheck(status exitnode.Status, err error) doctorpkg.Check {
	check := doctorpkg.Check{Category: "network", Code: "exit_node", Status: doctorpkg.StatusWarning, Summary: status.Line}
	switch {
	case err != nil:
		cause := []rune(causetext.Text(err))
		if len(cause) > 300 {
			cause = append(cause[:300], '…')
		}
		check.Summary = "The exit node could not be checked: " + string(cause)
		check.Recovery, check.Fix = "Run `pb exit status` again, or `pb exit off` to stop using the exit node.", "pb exit status"
	case status.State == exitnode.Active:
		check.Status = doctorpkg.StatusPass
	default:
		check.Recovery, check.Fix = "Bring "+status.Machine+" back online, or run `pb exit off` to stop using it.", "pb exit off"
	}
	return check
}
