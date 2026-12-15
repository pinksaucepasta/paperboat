package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/spf13/cobra"
)

// serviceScopes maps the --scope words to the server's scope values (port services only).
var serviceScopes = map[string]string{"machine": api.ServiceScopeMachine, "all-machines": api.ServiceScopeAllMachines, "top-level": api.ServiceScopeTopLevel}

// serviceCommands are the Services commands of pb service (publish a name on a machine: one of its ports, a
// host on its LAN, or a LAN network); main.go adds them to the group that already holds the unit's start/stop.
// A service never grants access: only the publisher reaches it until a policy rule allows others.
func serviceCommands() []*cobra.Command {
	return []*cobra.Command{servicePublishCommand(), serviceListCommand(), serviceRenameCommand(), serviceUnpublishCommand()}
}

// isServicesCommand tells a Services command from the unit's start/stop/restart/status under pb service.
func isServicesCommand(command *cobra.Command) bool {
	if command == nil || command.Parent() == nil || command.Parent().Name() != "service" {
		return false
	}
	switch command.Name() {
	case "publish", "ls", "list", "rename", "unpublish":
		return true
	}
	return false
}

func servicePublishCommand() *cobra.Command {
	command := &cobra.Command{Use: "publish <machine> <port|ip|host|cidr>", Short: "Publish a port, a LAN host or a LAN network of a machine", Long: `Publish a name on a machine. A port number names one of the machine's own ports
(--name is required). An IP address or a DNS name publishes a host the machine can reach on
its LAN; a network such as 192.168.1.0/24 publishes the whole range. --ports limits a LAN
service to some ports (default all); --scope applies to port services only. Without --name a
LAN service is named after what the device announced, else host-<last octet> or net-<a>-<b>-<c>-<d>-<length>.
The service is reachable only by you until a policy rule allows others. pb discover lists
the devices a machine can see and prints a ready pb service publish command for each.`,
		Example: "  pb service publish homelab 3000 --name app\n  pb service publish homelab 192.168.1.20 --name nas --ports 22,80,443\n  pb service publish homelab 192.168.1.0/24",
		Args:    commandArgs(cobra.ExactArgs(2)), RunE: runServicePublish}
	command.Flags().String("name", "", "the service name (a DNS label)")
	command.Flags().String("ports", "", "ports of a LAN service: all, or such as 22,80,8000-8100 (default all)")
	command.Flags().String("scope", "machine", "port services only: machine, all-machines or top-level")
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func runServicePublish(command *cobra.Command, args []string) error {
	target, err := parseServiceTarget(args[1])
	if err != nil {
		return err
	}
	in := api.ServicePublish{Kind: target.kind, Port: target.port, Target: target.target}
	in.Name, _ = command.Flags().GetString("name")
	if err := publishFlags(command, target, &in); err != nil {
		return err
	}
	client, err := backendClient(actionContext(command, args))
	if err != nil {
		return err
	}
	machine, err := resolveUserMachine(command.Context(), client, args[0])
	if err != nil {
		return friendlyCommandError(err)
	}
	in.MachineID = machine.ID
	if in.Name == "" {
		in.Name = defaultServiceName(target, neighborNames(command.Context(), client, machine.ID, target.target))
	}
	published, err := client.PublishService(command.Context(), in)
	if err != nil {
		return friendlyCommandError(err)
	}
	if wantsJSON(command) {
		return writeJSON(command.OutOrStdout(), published)
	}
	return printPublished(command.OutOrStdout(), published, machine.Alias)
}

// publishFlags validates --ports and --scope against the kind and fills them into the request.
func publishFlags(command *cobra.Command, target serviceTarget, in *api.ServicePublish) error {
	ports, _ := command.Flags().GetString("ports")
	scope, _ := command.Flags().GetString("scope")
	serverScope, known := serviceScopes[scope]
	if !known {
		return localArgumentError("--scope is machine, all-machines or top-level")
	}
	if target.kind == api.ServiceKindPort {
		if ports != "" {
			return localArgumentError("--ports is for a LAN host or network; a port service names the one port")
		}
		if in.Name == "" {
			return localArgumentError("a port service needs --name: the name is what <name>.<machine>.<domain> opens, for example --name app")
		}
		in.Scope = serverScope
		return nil
	}
	if command.Flags().Changed("scope") && serverScope != api.ServiceScopeMachine {
		return localArgumentError("--scope all-machines and top-level are for port services; a LAN service is named on its machine")
	}
	if ports == "" {
		ports = "all"
	}
	var err error
	in.Ports, err = canonicalPorts(ports)
	return err
}

// neighborNames reads the name hints the machine's last LAN scan recorded for an IP, so an unnamed publish is
// named like the device. Any failure just means no hints.
func neighborNames(ctx context.Context, client *api.Client, machineID, ip string) []string {
	if _, err := netip.ParseAddr(ip); err != nil {
		return nil // a DNS name or a network has no neighbour entry
	}
	found, err := client.Discovered(ctx, machineID)
	if err != nil {
		return nil
	}
	for _, neighbor := range found.Items {
		if neighbor.IP == ip {
			return neighbor.Names
		}
	}
	return nil
}

// printPublished says what was published and gives the commands that now work.
func printPublished(w io.Writer, s api.Service, alias string) error {
	var out strings.Builder
	fmt.Fprintf(&out, "Published %s on %s: %s.\n", s.FQDN, alias, serviceTargetText(s))
	if s.Address != "" {
		fmt.Fprintf(&out, "Local address: %s (works in every app on this computer).\n", s.Address)
	}
	out.WriteString("Try:\n")
	for _, line := range serviceTryLines(s) {
		fmt.Fprintf(&out, "  %s\n", line)
	}
	fmt.Fprintf(&out, "Only you can reach it until a policy rule allows others: pb policy get > policy.jsonc, add an allow rule with dst \"service:%s/%s\" and action \"private_access\", then pb policy set policy.jsonc.\n", alias, s.Name)
	_, err := io.WriteString(w, out.String())
	return err
}

// serviceTryLines are ready-to-run commands for a service, by what its ports include.
func serviceTryLines(s api.Service) []string {
	var lines []string
	has := func(port int) bool {
		return s.Kind == api.ServiceKindPort && s.Port == port || s.Kind != api.ServiceKindPort && portSetHas(s.Ports, port)
	}
	if s.Kind == api.ServiceKindSubnet {
		return []string{"any address in " + s.Target + " opens in a browser, and over ssh user@<address>, from this computer"}
	}
	if has(22) {
		lines = append(lines, "ssh user@"+s.FQDN)
	}
	if s.Kind == api.ServiceKindPort || has(80) || has(443) {
		scheme := "http"
		if has(443) && !has(80) {
			scheme = "https"
		}
		lines = append(lines, "open "+scheme+"://"+s.FQDN)
	}
	if len(lines) == 0 {
		lines = append(lines, "connect any app to "+s.FQDN)
	}
	return lines
}

func serviceTargetText(s api.Service) string {
	if s.Kind == api.ServiceKindPort {
		return "port " + strconv.Itoa(s.Port)
	}
	return s.Target + " (ports " + s.Ports + ")"
}

func serviceListCommand() *cobra.Command {
	command := &cobra.Command{Use: "ls [machine]", Aliases: []string{"list"}, Short: "List published services", Long: `List the services you may see: the ports and LAN hosts and networks published on
your machines, with the local 127.100.128.x address of each LAN host and whether you can
reach it. Say a machine to list only its services.`, Example: "  pb service ls\n  pb service ls homelab --json",
		Args: commandArgs(cobra.MaximumNArgs(1)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			machineID := ""
			if len(args) == 1 {
				machine, err := resolveUserMachine(command.Context(), client, args[0])
				if err != nil {
					return friendlyCommandError(err)
				}
				machineID = machine.ID
			}
			services, err := client.ListServices(command.Context(), machineID)
			if err != nil {
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), services)
			}
			return printServices(command.OutOrStdout(), services)
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func printServices(w io.Writer, services []api.Service) error {
	if len(services) == 0 {
		_, err := fmt.Fprintln(w, "No services. Publish one with pb service publish <machine> <port|ip|host|cidr>.")
		return err
	}
	writer := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ADDRESS\tKIND\tTARGET\tLOCAL\tNOTE")
	for _, s := range services {
		target := s.Target
		if s.Kind == api.ServiceKindPort {
			target = "port " + strconv.Itoa(s.Port)
		} else if s.Ports != "" {
			target += " ports " + s.Ports
		}
		note := ""
		switch {
		case s.Shadowed:
			note = "shadowed: a machine has this name and wins"
		case !s.ReachableByYou:
			note = "you cannot reach it yet: a policy rule must allow you"
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", s.FQDN, s.Kind, target, s.Address, note)
	}
	return writer.Flush()
}

// refusalError is a state the user fixes (not wrong arguments): its message is shown as written and the
// command help is not printed.
func refusalError(message string) error {
	return usageError{err: errors.New(message), publicMessage: message, refusal: true}
}

// resolveService finds one service by id or by <name>.<machine>.
func resolveService(ctx context.Context, client *api.Client, ref string) (api.Service, error) {
	services, err := client.ListServices(ctx, "")
	if err != nil {
		return api.Service{}, friendlyCommandError(err)
	}
	var matches []api.Service
	for _, s := range services {
		if s.ID == ref || strings.EqualFold(s.Name+"."+s.MachineAlias, ref) || strings.EqualFold(s.FQDN, ref) {
			matches = append(matches, s)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return api.Service{}, refusalError("no service with that name or id here; pb service ls shows the services, as <name>.<machine>")
	}
	return api.Service{}, refusalError("that name matches several services; use the service id from pb service ls --json")
}

func serviceRenameCommand() *cobra.Command {
	command := &cobra.Command{Use: "rename <service> <new-name>", Short: "Rename a published service", Long: `Give a published service a new name. <service> is <name>.<machine> or its id. The
old address stops working at once and the new one takes its place; who may reach the
service does not change.`, Example: "  pb service rename nas.homelab files",
		Args: commandArgs(cobra.ExactArgs(2)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			found, err := resolveService(command.Context(), client, args[0])
			if err != nil {
				return err
			}
			renamed, err := client.RenameService(command.Context(), found.ID, args[1])
			if err != nil {
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), renamed)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "Renamed %s to %s.\n", found.FQDN, renamed.FQDN)
			return err
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func serviceUnpublishCommand() *cobra.Command {
	command := &cobra.Command{Use: "unpublish <service>", Short: "Remove a published service", Long: `Remove a published service. <service> is <name>.<machine> or its id. Its address
stops working for everyone at once; the port, host or network itself is not touched,
and you can publish it again.`, Example: "  pb service unpublish nas.homelab",
		Args: commandArgs(cobra.ExactArgs(1)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			found, err := resolveService(command.Context(), client, args[0])
			if err != nil {
				return err
			}
			if err := client.UnpublishService(command.Context(), found.ID); err != nil {
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), map[string]string{"id": found.ID, "fqdn": found.FQDN})
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "Unpublished %s.\n", found.FQDN)
			return err
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}
