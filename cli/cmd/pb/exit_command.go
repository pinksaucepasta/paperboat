package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	hostconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/spf13/cobra"
)

// exitCobraCommand is the one `pb exit` parent: use/off/status pick this computer's exit node; offer/stop (machine
// managers) say which machines may be one.
func exitCobraCommand() *cobra.Command {
	exit := &cobra.Command{Use: "exit", Short: "Send browser traffic through one of your machines", Long: `Use a machine as an exit node: web browsing and apps that use the system proxy on this
computer then reach the internet through that machine. Other apps keep using your own
network; one that supports a SOCKS5 proxy can use the address pb exit status prints. While
the exit node is offline, what goes to it is blocked, not sent directly. Stopping Paperboat puts
the system proxy back, and browsers use your own network until it runs again. Machine managers
offer a machine; the policy action exit_node decides who may use it (its owner always may).`, Args: commandArgs(cobra.NoArgs)}
	exit.AddCommand(exitUseCommand(), exitOffCommand(), exitStatusCommand(), exitOfferCommand(true), exitOfferCommand(false))
	return exit
}

func exitUseCommand() *cobra.Command {
	command := &cobra.Command{Use: "use <machine>", Short: "Send browser traffic through a machine", Long: `Send web browsing and apps that use the system proxy on this computer through <machine>. The machine
must be offered as an exit node and the policy must allow you the action exit_node on it.
Addresses on your own network, private ranges and Paperboat's own names never go through
it. The choice is kept for this OS user until pb exit off or pb logout; the local proxy
picks it up within a few seconds. A proxy setting you or your company already made is left in
place, and web browsing then does not go through the machine.`, Example: "  pb exit use homelab", Args: commandArgs(cobra.ExactArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			// None of the three answers needs another: asked together, each still decides. The machine's lookup, for a name
			// the running service does not hold, has its own client: it may bind it to another workspace.
			lookup, err := client.ForWorkspace(client.Workspace())
			if err != nil {
				return err
			}
			var asked sync.WaitGroup
			var machine api.UserMachine
			var services []api.MachineServicesMachine
			var configuration clientapi.ClientConfiguration
			var machineErr, servicesErr, configurationErr error
			asked.Go(func() {
				machine, machineErr = resolveMachineWarmFirst(command.Context(), args[0], func() (*api.Client, error) { return lookup, nil })
			})
			asked.Go(func() { services, servicesErr = client.MachineServices(command.Context()) })
			asked.Go(func() { configuration, configurationErr = client.ClientConfiguration(command.Context()) })
			asked.Wait()
			if machineErr != nil {
				return friendlyCommandError(machineErr)
			}
			allowed, err := exitNodeAllowed(services, servicesErr, machine.ID, client.Workspace())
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
			if configurationErr != nil {
				return friendlyCommandError(configurationErr)
			}
			selection := exitnode.Selection{MachineID: machine.ID, Alias: machine.Alias, Workspace: client.Workspace(), SelectedAt: time.Now().UTC(),
				Direct: hostNames(client.ServerURL(), configuration.ConsoleURL, configuration.MachinesURL)}
			if err := exitnode.Save(path, selection); err != nil {
				return err
			}
			awaitBrowsers(command.Context())
			return writeExitStatus(command, onThisComputer(command.Context(), exitnode.Evaluate(selection, true, true, machine.Online)))
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func exitOfferCommand(offer bool) *cobra.Command {
	use, short, done := "stop <machine>", "Stop offering a machine as an exit node", "is no longer offered as an exit node"
	if offer {
		use, short, done = "offer <machine>", "Offer a machine as an exit node", "is offered as an exit node"
	}
	long := `Machine managers only. The offer is for the active workspace, or the one --workspace names, and for no other the
machine is in. The machine must be online for the offer to take effect. Who may use it is decided by the exit_node policy action; the machine's owner may always use it.`
	if !offer {
		long = `Machine managers only. Withdraw the machine's offer as an exit node in the active workspace, or the one --workspace names: what the people using it as
their exit node send through it is blocked at once, until they run pb exit off. The machine itself is not touched, and you can offer it again later.`
	}
	command := &cobra.Command{Use: use, Short: short, Long: long, Example: "  pb exit " + strings.Fields(use)[0] + " homelab",
		Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			machine, err := resolveMachineWarmFirst(command.Context(), args[0], func() (*api.Client, error) { return client, nil })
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
sending anything to it, and web browsing goes back to your own network.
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
	command := &cobra.Command{Use: "status", Short: "Show whether traffic goes through an exit node", Long: `Show the exit node this computer uses, what goes through it and what does not. While the
exit node is offline, or you may no longer use it, web browsing is blocked instead of going
out through your own network. The status also prints the SOCKS5 address for other apps.`, Args: commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, args []string) error {
			status, err := exitNodeStatus(command, args)
			if err != nil {
				return err
			}
			return writeExitStatus(command, onThisComputer(command.Context(), status))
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
	services, err := client.MachineServices(command.Context())
	allowed, err := exitNodeAllowed(services, err, selection.MachineID, selection.Workspace)
	if err != nil || allowed {
		return exitnode.Evaluate(selection, true, allowed, true), err
	}
	// The answer lists only machines that are online: an exit node missing from it may just be offline.
	lookup, err := client.ForWorkspace(selection.Workspace)
	if err != nil {
		return exitnode.Status{}, fmt.Errorf("read exit node %s: %w", selection.Alias, err)
	}
	machine, err := lookup.GetUserMachine(command.Context(), selection.MachineID)
	var refused *api.APIError
	if errors.As(err, &refused) && refused.Code == api.TeamSSORequiredCode {
		return exitnode.WaitsForSignIn(selection, refused.Error()), nil
	}
	var noWorkspace *api.WorkspaceAccessError
	if err != nil && !errors.As(err, &noWorkspace) && !(errors.As(err, &refused) && refused.Status == http.StatusNotFound) {
		return exitnode.Status{}, fmt.Errorf("read exit node %s: %w", selection.Alias, err)
	}
	offline := err == nil && !machine.Online
	return exitnode.Evaluate(selection, true, offline, false), nil
}

// exitNodeAllowed is the viewer snapshot's answer: the machine is online and offered, and the policy allows this user exit_node,
// in workspace.
func exitNodeAllowed(items []api.MachineServicesMachine, err error, machineID, workspace string) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("read which exit nodes you may use: %w", err)
	}
	for _, item := range items {
		if item.MachineID == machineID {
			return slices.Contains(item.ExitWorkspaces, workspace), nil
		}
	}
	return false, nil
}

// hostNames are the host names of urls, without repeats.
func hostNames(urls ...string) []string {
	var names []string
	for _, raw := range urls {
		if parsed, err := url.Parse(raw); err == nil && parsed.Hostname() != "" && !slices.Contains(names, parsed.Hostname()) {
			names = append(names, parsed.Hostname())
		}
	}
	return names
}

// awaitBrowsers gives the running service the few seconds it needs to set the system proxy, so that pb exit use tells the
// result. What is not set by then is said in the status.
func awaitBrowsers(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if browser, _ := hostDependenciesOf(ctx).localProxy(ctx); browser != string(privateproxyconfig.BrowserUnset) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// onThisComputer adds this computer's browser setting and SOCKS5 address to a selected exit node's status.
func onThisComputer(ctx context.Context, status exitnode.Status) exitnode.Status {
	if status.State == exitnode.Off {
		return status
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	status = status.OnThisComputer(hostDependenciesOf(ctx).localProxy(ctx))
	if guard, err := installDependenciesOf(ctx).guardStatus(ctx); err == nil && guard.StillDirect && status.State == exitnode.Active {
		status.Line += " Some connections that were open before may still go directly: close and reopen the program to end them."
	}
	return status
}

// readLocalProxy reads the system proxy setting of this OS user and the address of their local proxy.
func readLocalProxy(ctx context.Context) (browser, socks5 string) {
	setting, err := privateproxyconfig.BrowserProxy(ctx)
	if err != nil {
		setting = privateproxyconfig.BrowserUnset
	}
	return string(setting), privatetunnelproxy.SOCKSAddress(ctx, privatetunnelproxy.AddressPath(hostconfig.RuntimeRoot()))
}

func exitSelectionPath(ctx context.Context) (string, error) {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return "", fmt.Errorf("find this computer's Paperboat state folder: %w", err)
	}
	return exitnode.Path(paths.StateRoot), nil
}

// writeExitNodeLine is pb status's line about a selected exit node, from what the daemon knows: while its machine is
// offline, web browsing is blocked. An account the daemon has not read says nothing.
func writeExitNodeLine(ctx context.Context, w io.Writer, account *localapi.AccountStatus) {
	path, err := exitSelectionPath(ctx)
	if err != nil || account == nil {
		return
	}
	selection, selected, err := exitnode.Load(path)
	if err != nil || !selected {
		return
	}
	allowed, online := false, false
	for _, node := range account.ExitNodes {
		if node.ID == selection.MachineID && slices.Contains(node.Workspaces, selection.Workspace) {
			allowed, online = true, node.Online
		}
	}
	fmt.Fprintln(w, "Exit node: "+onThisComputer(ctx, exitnode.Evaluate(selection, true, allowed, online)).Line)
}

func writeExitStatus(command *cobra.Command, status exitnode.Status) error {
	if wantsJSON(command) {
		return writeJSON(command.OutOrStdout(), status)
	}
	lines := status.Line
	if status.OtherApps != "" {
		lines += "\n" + status.OtherApps
	}
	_, err := fmt.Fprintln(command.OutOrStdout(), lines)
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
		status, err := exitNodeStatus(command, nil)
		return doctorExitNodeCheck(onThisComputer(command.Context(), status), err)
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
	case status.State == exitnode.Active && status.Browser == string(privateproxyconfig.BrowserPaperboat):
		check.Status = doctorpkg.StatusPass
	case status.State == exitnode.Active:
		check.Recovery, check.Fix = "Run `pb exit status` for what goes through it, or `pb exit off` to stop using it.", "pb exit status"
	case status.State == exitnode.SignInDue:
		check.Recovery, check.Fix = "Run `pb switch` and choose the team to sign in again, or `pb exit off` to stop using it.", "pb switch"
	default:
		check.Recovery, check.Fix = "Bring "+status.Machine+" back online, or run `pb exit off` to stop using it.", "pb exit off"
	}
	return check
}
