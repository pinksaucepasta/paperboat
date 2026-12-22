package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/spf13/cobra"
)

var errDiscoverStillBusy = errors.New("the scan is still running")

func discoverCobraCommand() *cobra.Command {
	command := &cobra.Command{Use: "discover <machine>", Short: "Find hosts on a machine's network to publish", Long: `Ask a machine to look at its local network and list what it sees: the neighbour
table and devices that announce names over mDNS. It never sweeps ports. Each device is
shown with a ready pb service publish command. When that shows no one, the machine greets the
addresses near it and looks again; --warm does so from the start, for quiet devices. pb waits up to 30 seconds; results
are kept for 24 hours.`, Example: "  pb discover homelab\n  pb discover homelab --warm --json",
		Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			machine, err := resolveUserMachine(command.Context(), client, args[0])
			if err != nil {
				return friendlyCommandError(err)
			}
			warm, _ := command.Flags().GetBool("warm")
			if err := client.StartDiscovery(command.Context(), machine.ID, warm); err != nil {
				return friendlyCommandError(err)
			}
			found, err := waitForDiscovery(command.Context(), client, machine.ID)
			if errors.Is(err, errDiscoverStillBusy) {
				return refusalError(fmt.Sprintf("%s did not finish scanning within %s; run pb discover %s again in a minute (results stay for 24 hours)", machine.Alias, timingsOf(command.Context()).discoverWait, machine.Alias))
			}
			if err != nil {
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), found)
			}
			return printDiscovered(command.OutOrStdout(), machine.Alias, found)
		}}
	command.Flags().Bool("warm", false, "greet the addresses near the machine first so quiet hosts show up")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// waitForDiscovery polls the scan result with growing pauses until it is done or failed, or the wait ends.
func waitForDiscovery(ctx context.Context, client *api.Client, machineID string) (api.Discovered, error) {
	timings := timingsOf(ctx)
	ctx, cancel := context.WithTimeout(ctx, timings.discoverWait)
	defer cancel()
	pause := timings.discoverPollInitial
	for {
		found, err := client.Discovered(ctx, machineID)
		switch {
		case err != nil && ctx.Err() != nil:
			return found, errDiscoverStillBusy
		case err != nil:
			return found, err
		case found.State == wire.DiscoveryDone:
			return found, nil
		case found.State == wire.DiscoveryFailed:
			return found, refusalError("the scan failed on the machine: " + cmp.Or(found.Error, "no reason given") + ". Once that is fixed, run pb discover again")
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return found, errDiscoverStillBusy
		case <-timer.C:
		}
		pause = min(pause*2, timings.discoverPollMaximum)
	}
}

func printDiscovered(w io.Writer, alias string, found api.Discovered) error {
	if len(found.Items) == 0 {
		_, err := fmt.Fprintf(w, "%s found no hosts on its network. It greeted the addresses near it and listened for hosts that announce themselves.\n"+
			"Check that the host is on and on the same network. If you know its address, publish it: pb service publish %s <address>\n", alias, alias)
		return err
	}
	writer := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ADDRESS\tNAME\tMAC\tVIA\tPUBLISH")
	for _, n := range found.Items {
		name := "-"
		if len(n.Names) > 0 {
			name = n.Names[0]
		}
		publish := publishHint(alias, n)
		if n.PublishedServiceID != "" {
			publish = "already published"
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", n.IP, name, strings.TrimSpace(n.MAC+" "+n.Vendor), strings.Join(n.Sources, ","), publish)
	}
	return writer.Flush()
}

// publishHint is the ready-to-copy publish command for a neighbour: named after the host, and limited to
// the ports it announced over mDNS when it announced any.
func publishHint(alias string, n api.Neighbor) string {
	hint := "pb service publish " + alias + " " + n.IP + " --name " + defaultServiceName(serviceTarget{kind: wire.KindHost, target: n.IP}, n.Names)
	var ports []string
	for _, s := range n.MDNSServices {
		port := strconv.Itoa(s.Port)
		if strings.HasSuffix(s.Type, "._udp") {
			port += "/udp"
		}
		ports = append(ports, port)
	}
	if canonical, err := canonicalPorts(strings.Join(ports, ",")); len(ports) > 0 && err == nil {
		hint += " --ports " + canonical
	}
	return hint
}

func wakeCobraCommand() *cobra.Command {
	command := &cobra.Command{Use: "wake <service>", Short: "Wake a published LAN host with Wake-on-LAN", Long: `Ask the machine that published a LAN host to send it a Wake-on-LAN magic packet. The
machine must be online on the same network as the host, and the host's MAC address must
be known: it is recorded when you publish a host that pb discover has seen. <service> is
<name>.<machine> or its id.`, Example: "  pb wake nas.homelab",
		Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			found, err := resolveService(command.Context(), client, args[0])
			if err != nil {
				return err
			}
			if err := client.WakeService(command.Context(), found.ID); err != nil {
				var refused *api.APIError
				if errors.As(err, &refused) && refused.Status == http.StatusConflict && refused.Code == "no_mac" {
					return refusalError(fmt.Sprintf("%s has no MAC address to wake: run pb discover %s, then publish the host again so its MAC is recorded", found.FQDN, found.MachineAlias))
				}
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), map[string]string{"id": found.ID, "fqdn": found.FQDN, "state": "requested"})
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "Asked %s to send a wake-up packet to %s. It can take a minute to start.\n", found.MachineAlias, found.FQDN)
			return err
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}
