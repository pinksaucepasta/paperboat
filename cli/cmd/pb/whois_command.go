package main

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

func whoisCommand() *cobra.Command {
	command := &cobra.Command{Use: "whois <address:port>", Short: "Show who is connecting to an app on this machine", Args: commandArgs(cobra.ExactArgs(1)), RunE: actionWhois}
	command.Flags().Bool("udp", false, "the app uses UDP")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func actionWhois(command *cobra.Command, args []string) error {
	address, err := netip.ParseAddrPort(args[0])
	if err != nil {
		return localArgumentError("Give the address and port your app sees the connection come from, such as 127.0.0.1:52144.")
	}
	network := "tcp"
	if udp, _ := command.Flags().GetBool("udp"); udp {
		network = "udp"
	}
	paths, err := hostDependenciesOf(command.Context()).daemonPaths()
	if err != nil {
		return err
	}
	client, err := localapi.NewClient(paths.SocketPath, localapi.WorkerOpenSSHTimeout+time.Second)
	if err != nil {
		return err
	}
	who, err := client.Whois(command.Context(), network, address)
	if err != nil {
		return fmt.Errorf("ask the Paperboat service on this machine: %w", err)
	}
	if who == (appidentity.Visitor{}) {
		message := "no open Paperboat connection comes from " + address.String()
		if netip.MustParsePrefix(machineloopback.CanonicalCIDR).Contains(address.Addr()) {
			message = address.String() + " is where a machine or service is reached, not where a connection comes from. Run pb whois on the machine the app runs on, with the address the app sees, such as 127.0.0.1:52144. `pb service ls` shows what an address belongs to"
		}
		return refusalError(message)
	}
	output := command.OutOrStdout()
	if asJSON, _ := command.Flags().GetBool("json"); asJSON {
		return json.NewEncoder(output).Encode(who)
	}
	if who.Token != "" {
		_, err = fmt.Fprintf(output, "Token:   %q\n", who.Token)
		return err
	}
	_, err = fmt.Fprintf(output, "Email:   %s\nName:    %q\nUser ID: %s\n", who.Email, who.Name, who.UserID)
	return err
}
