package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"github.com/spf13/cobra"
)

// serviceScopes maps the --scope words to the server's scope values.
var serviceScopes = map[string]string{"machine": wire.ScopeMachine, "all-machines": wire.ScopeAllMachines, "top-level": wire.ScopeTopLevel}

// serviceCommand is `pb service`: publish a name on a machine (one of its ports, a host on its LAN, or a LAN
// network). A service never grants access: only the publisher reaches it until a policy rule allows others.
func serviceCommand() *cobra.Command {
	command := &cobra.Command{Use: "service", Short: "Publish Services: names for ports and LAN hosts of a machine"}
	command.AddCommand(servicePublishCommand(), serviceListCommand(), serviceHostsCommand(), serviceRenameCommand(), serviceTargetCommand(), serviceUnpublishCommand(), servicePortsCommand())
	return command
}

func servicePublishCommand() *cobra.Command {
	command := &cobra.Command{Use: "publish <machine> <port|ip|host|subnet>", Short: "Publish a port, a host or a subnet through a machine", Long: `Publish something a machine can reach, so you can use it from your other machines.

A port number names one of the machine's own ports (--name is required). An IP address or a
DNS name publishes one host on the machine's network. A subnet such as 192.168.1.0/24 publishes
every host in it: pb scans it, and each host gets its own address when it is found or first used.

Every published host gets a 127.100.128.x address that works in every app on your computers:
browsers, ssh, databases. pb prints it with ready commands for the ports it finds; add a port
with --ports or pb service ports add. A host also has the name <name>.<domain> for browsers
(https) and ssh, or <name>.<machine>.<domain> with --scope machine. In a team only admins can
set the short name; for others the default is the name under the machine.

With --on, the port is an app's on another device: a host you published on this machine, by its
name, or a host in a subnet you published, by its address. Only that port opens, in a browser, at
<name>.<host>.<domain>, or at <name>.<domain> with --scope top-level. It ends when the host or
subnet it is on is unpublished.

Only you can reach a new service until an access rule allows others. pb discover lists the hosts
a machine sees.`,
		Example: "  pb service publish homelab 3000 --name app\n  pb service publish homelab 8000 --name lanapp --on nas\n  pb service publish homelab 192.168.1.20 --name nas --ports 22,80,443\n  pb service publish homelab 192.168.1.20 --name nas --scope machine\n  pb service publish homelab 192.168.1.0/24",
		Args:    commandArgs(cobra.ExactArgs(2)), RunE: runServicePublish}
	command.Flags().String("name", "", "the service name (a DNS label)")
	command.Flags().String("ports", "", "ports of a LAN service, such as 22,80,8000-8100,53/udp; common ports found on the host are added")
	command.Flags().String("on", "", "for a port: the published host it is on, or the address of a host in a published subnet")
	command.Flags().String("scope", "", "the address to show: machine (<name>.<machine>, a port's default), top-level (<name> alone, a host's default) or, for a port, all-machines; <name>.<machine> always works")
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
	in.On, _ = command.Flags().GetString("on")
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
	if in.On != "" {
		if err := standOn(command.Context(), client, machine, &in); err != nil {
			return err
		}
	}
	if in.Name == "" {
		in.Name = defaultServiceName(target, neighborNames(command.Context(), client, machine.ID, target.target))
	}
	published, err := client.PublishService(command.Context(), in)
	if err != nil {
		return friendlyCommandError(err)
	}
	if published.PortsChecking {
		progress := command.ErrOrStderr()
		if wantsJSON(command) {
			progress = io.Discard
		}
		checked := hostruntimecmd.StartWaitStep(progress, "Checking ports...")
		published = waitForPortCheck(command.Context(), client, published)
		checked(!published.PortsChecking)
	}
	if published.Kind == wire.KindHost {
		published = servicesHere([]api.Service{published}, movedAddresses(command.Context()), namesHere(command.Context()))[0]
	}
	if wantsJSON(command) {
		return writeJSON(command.OutOrStdout(), published)
	}
	var names sshnames.Endings
	if published.Kind == wire.KindSubnet || wire.HasPort(string(published.Ports), 22) { // these print a name for ssh
		names = namesHereOr(command.Context(), client)
	}
	return printPublished(command.OutOrStdout(), published, machine.Alias, names)
}

// standOn turns in, a port on the device in.On names (a published host's name or address, or an address in a published subnet),
// into what the server takes.
func standOn(ctx context.Context, client *api.Client, machine api.UserMachine, in *api.ServicePublish) error {
	services, err := client.ListServices(ctx, machine.ID)
	if err != nil {
		return friendlyCommandError(err)
	}
	named := func(s api.Service) bool {
		name := bareMachineName(ctx, nil, in.On)
		return s.Kind == wire.KindHost && (s.ID == in.On || strings.EqualFold(s.Target, in.On) || strings.EqualFold(s.Name, name) ||
			slices.ContainsFunc(s.Names, func(other string) bool { return strings.EqualFold(other, name) }))
	}
	ip, _ := netip.ParseAddr(in.On)
	index := slices.IndexFunc(services, named)
	if index < 0 {
		index = slices.IndexFunc(services, func(s api.Service) bool {
			subnet, err := netip.ParsePrefix(s.Target)
			return s.Kind == wire.KindSubnet && err == nil && subnet.Contains(ip)
		})
		in.Target = in.On
	}
	if index < 0 {
		return refusalError("no published host or subnet of " + machine.Alias + " has " + in.On + "; publish it first, such as pb service publish " + machine.Alias + " 192.168.1.20 --name nas")
	}
	in.Kind, in.On = wire.KindHostPort, services[index].ID
	return nil
}

// waitForPortCheck follows a published host until its port check ends, at most commandTimings.portCheckWait; the service it
// returns may still be checking (PortsChecking), and a failed read just ends the wait.
func waitForPortCheck(ctx context.Context, client *api.Client, s api.Service) api.Service {
	timings := timingsOf(ctx)
	ctx, cancel := context.WithTimeout(ctx, timings.portCheckWait)
	defer cancel()
	for s.PortsChecking {
		select {
		case <-ctx.Done():
			return s
		case <-time.After(timings.portCheckPoll):
		}
		services, err := client.ListServices(ctx, s.MachineID)
		if err != nil {
			return s
		}
		for _, listed := range services {
			if listed.ID == s.ID {
				s = listed
			}
		}
	}
	return s
}

// publishFlags validates --ports and --scope against the kind and fills them into the request.
func publishFlags(command *cobra.Command, target serviceTarget, in *api.ServicePublish) error {
	ports, _ := command.Flags().GetString("ports")
	scope, _ := command.Flags().GetString("scope")
	serverScope, known := serviceScopes[scope]
	if scope != "" && !known {
		return localArgumentError("--scope is machine, all-machines or top-level")
	}
	if target.kind == wire.KindPort {
		if ports != "" {
			return localArgumentError("--ports is for a host or a subnet; a port service names the one port")
		}
		if in.Name == "" {
			return localArgumentError("a port service needs --name: the name is what <name>.<machine>.<domain> opens, for example --name app")
		}
		if in.On != "" && serverScope == wire.ScopeAllMachines {
			return localArgumentError("--scope all-machines is for a port of the machines themselves; with --on use machine or top-level")
		}
		in.Scope = serverScope // empty: the one it has, a new one is under its machine
		return nil
	}
	if in.On != "" {
		return localArgumentError("--on is for a port: pb service publish <machine> <port> --name <name> --on <host>")
	}
	switch {
	case serverScope == wire.ScopeAllMachines:
		return localArgumentError("--scope all-machines is for a port, which every machine has; a host takes top-level or machine")
	case serverScope == wire.ScopeTopLevel && target.kind == wire.KindSubnet:
		return localArgumentError("--scope top-level is for a port or a host; a subnet is named on its machine")
	}
	in.Scope = serverScope // empty: the server gives a host the short name when this person may set it
	if ports == "" {
		return nil // found by the check of the host when it is published, or added with pb service ports
	}
	listed, err := canonicalPorts(ports)
	in.Ports = wire.PortList(listed)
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
func printPublished(w io.Writer, s api.Service, alias string, names sshnames.Endings) error {
	var out strings.Builder
	fmt.Fprintf(&out, "Published %s: %s.\n", serviceTargetText(s), serviceName(s))
	switch {
	case s.Kind == wire.KindSubnet:
		fmt.Fprintf(&out, "%s is scanning it. Hosts get an address as they are found: pb service hosts %s.%s\nssh reaches any host in it: ssh user@<address>.%s\n", alias, s.Name, alias, names.ShownHost(strings.TrimPrefix(s.FQDN, s.Name+".")))
	case browserOnly(s):
		fmt.Fprintf(&out, "Open https://%s\n", s.FQDN)
	default:
		fmt.Fprintf(&out, "Address: %s (works in every app on this computer)\n", s.Address)
		for _, line := range connectLines(s.Address, string(s.Ports)) {
			fmt.Fprintf(&out, "  %s\n", line)
		}
		fmt.Fprintf(&out, "Browser: https://%s\n", s.FQDN)
		if wire.HasPort(string(s.Ports), 22) {
			fmt.Fprintf(&out, "By name, over ssh: ssh user@%s\n", names.ShownHost(s.FQDN))
		}
		if s.PortsChecking {
			fmt.Fprintf(&out, "Still checking its ports; pb service ls shows them.\n")
		} else if s.Ports == "" {
			fmt.Fprintf(&out, "No open port found. Add the one it uses: pb service ports add %s <port>\n", serviceName(s))
		}
	}
	fmt.Fprintf(&out, "Only you can reach it until an access rule allows others (pb policy).\n")
	_, err := io.WriteString(w, out.String())
	return err
}

// serviceName is a service's name without the domain, as pb shows it and the commands take it, with its other names.
func serviceName(s api.Service) string {
	if len(s.Names) == 0 {
		return s.Name // the same port on every machine
	}
	return s.Names[0]
}

func serviceTargetText(s api.Service) string {
	if s.Kind == wire.KindPort {
		return "port " + strconv.Itoa(s.Port)
	}
	if s.Kind == wire.KindHostPort {
		return "port " + strconv.Itoa(s.Port) + " of " + s.Target
	}
	return s.Target + " (" + servicePortsText(s) + ")"
}

// browserOnly reports a service that is one port with a name for browsers: it has no address of its own.
func browserOnly(s api.Service) bool { return s.Kind == wire.KindPort || s.Kind == wire.KindHostPort }

// servicePortsText says a LAN service's ports, or that it has none yet (or is still being checked).
func servicePortsText(s api.Service) string {
	switch {
	case s.Ports != "":
		return "ports " + string(s.Ports)
	case s.PortsChecking:
		return "checking"
	}
	return "none yet"
}

func serviceListCommand() *cobra.Command {
	command := &cobra.Command{Use: "ls [machine]", Aliases: []string{"list"}, Short: "List published services", Long: `List published services with the address to use: a 127.100.128.x address for a host, which works
in every app on this computer, or a browser address for a port. Name a machine to list only its
services; pb service hosts lists a subnet's hosts.`, Example: "  pb service ls\n  pb service ls homelab --json",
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
			services = servicesHere(services, movedAddresses(command.Context()), namesHere(command.Context()))
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), services)
			}
			return printServices(command.OutOrStdout(), services)
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// serviceHostsCommand lists the hosts of a published subnet and their addresses, or gives one an address.
func serviceHostsCommand() *cobra.Command {
	command := &cobra.Command{Use: "hosts <subnet> [ip]", Short: "Show the hosts of a published subnet and their addresses", Long: `List the hosts of a published subnet with the 127.100.128.x address each one has on your
computers. Hosts appear when the machine finds them or when someone first uses them. Name an IP
address in the subnet to give that host an address now. <subnet> is <name>.<machine> or its id.`,
		Example: "  pb service hosts office.homelab\n  pb service hosts office.homelab 192.168.1.50",
		Args:    commandArgs(cobra.RangeArgs(1, 2)), RunE: func(command *cobra.Command, args []string) error {
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			found, err := resolveService(command.Context(), client, args[0])
			if err != nil {
				return err
			}
			if found.Kind != wire.KindSubnet {
				return refusalError(serviceName(found) + " is not a subnet; pb service ls shows its address")
			}
			var hosts []api.SubnetHost
			if len(args) == 2 {
				host, err := client.AddSubnetHost(command.Context(), found.ID, args[1])
				if err != nil {
					return friendlyCommandError(err)
				}
				hosts = []api.SubnetHost{host}
			} else if hosts, err = client.SubnetHosts(command.Context(), found.ID); err != nil {
				return friendlyCommandError(err)
			}
			hosts = subnetHostsHere(found.ID, hosts, movedAddresses(command.Context()))
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), hosts)
			}
			return printSubnetHosts(command.OutOrStdout(), found, hosts)
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

// movedAddresses are the published hosts this computer serves at another address than the server's (lanroute.Routes);
// nil when Paperboat is not running here, where no address works anyway.
func movedAddresses(ctx context.Context) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	routes, _ := daemonLANRoutes(ctx)
	return routes.Moved
}

// servicesHere is services as this computer reaches them: their addresses, and their names under the shown domain.
func servicesHere(services []api.Service, moved map[string]string, names sshnames.Endings) []api.Service {
	for i := range services {
		services[i].Address = cmp.Or(moved[services[i].ID], services[i].Address)
		services[i].FQDN = names.BrowserHost(services[i].FQDN)
	}
	return services
}

func subnetHostsHere(subnetID string, hosts []api.SubnetHost, moved map[string]string) []api.SubnetHost {
	for i := range hosts {
		// A device published as a service of its own moves under that service's id.
		id := cmp.Or(hosts[i].ServiceID, lanroute.HostID(subnetID, hosts[i].Address))
		hosts[i].Address = cmp.Or(moved[id], hosts[i].Address)
	}
	return hosts
}

func printSubnetHosts(w io.Writer, subnet api.Service, hosts []api.SubnetHost) error {
	if len(hosts) == 0 {
		_, err := fmt.Fprintf(w, "No hosts found in %s yet. Scan again with pb discover %s, or add one: pb service hosts %s <ip>\n", subnet.Target, subnet.MachineAlias, serviceName(subnet))
		return err
	}
	writer := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ADDRESS\tHOST\tNAME\tPORTS")
	for _, h := range hosts {
		ports := servicePortsText(api.Service{Ports: h.Ports, PortsChecking: h.PortsChecking})
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n", h.Address, h.IP, h.Name, strings.TrimPrefix(ports, "ports "))
	}
	return writer.Flush()
}

func printServices(w io.Writer, services []api.Service) error {
	if len(services) == 0 {
		_, err := fmt.Fprintln(w, "No services. Publish one with pb service publish <machine> <port|ip|host|subnet>.")
		return err
	}
	writer := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "SERVICE\tADDRESS\tTARGET\tPORTS\tNOTE")
	for _, s := range services {
		name, address, target, ports := serviceName(s), s.Address, s.Target, strings.TrimPrefix(servicePortsText(s), "ports ")
		switch {
		case s.Kind == wire.KindPort:
			address, target, ports = "https://"+s.FQDN, "this machine", strconv.Itoa(s.Port)
			if s.Scope == wire.ScopeAllMachines {
				target = "every machine"
			}
		case s.Kind == wire.KindHostPort:
			address, ports = "https://"+s.FQDN, strconv.Itoa(s.Port)
		case s.Kind == wire.KindSubnet:
			address, ports = strconv.Itoa(s.HostCount)+" hosts", "any"
		}
		note := ""
		if !s.ReachableByYou {
			note = "no access yet: an access rule must allow you"
		}
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", name, address, target, ports, note)
	}
	return writer.Flush()
}

// refusalError is a state the user fixes (not wrong arguments): its message is shown as written and the
// command help is not printed.
func refusalError(message string) error {
	return usageError{err: errors.New(message), publicMessage: message, refusal: true}
}

// resolveService finds one service by id, by one of its names, or by its name without the machine when only one has it.
func resolveService(ctx context.Context, client *api.Client, ref string) (api.Service, error) {
	name := bareMachineName(ctx, nil, ref) // <name>.<machine>, with any ending
	services, err := client.ListServices(ctx, "")
	if err != nil {
		return api.Service{}, friendlyCommandError(err)
	}
	var matches, short []api.Service
	for _, s := range services {
		if strings.EqualFold(s.Name, name) {
			short = append(short, s)
		}
		if s.ID == ref || strings.EqualFold(serviceName(s), name) || slices.ContainsFunc(s.Names, func(other string) bool { return strings.EqualFold(other, name) }) || strings.EqualFold(s.FQDN, ref) {
			matches = append(matches, s)
		}
	}
	if len(matches) == 0 { // a full name or id wins over another service's short name
		matches = short
	}
	switch len(matches) {
	case 1:
		return servicesHere(matches, nil, namesHere(ctx))[0], nil
	case 0:
		return api.Service{}, refusalError("no service with that name or id here; pb service ls shows the services")
	}
	choices := make([]string, 0, len(matches))
	for _, s := range matches {
		choices = append(choices, serviceName(s)+" ("+s.ID+")")
	}
	return api.Service{}, refusalError("that name matches several services: " + strings.Join(choices, ", ") + "; use one of these names or ids")
}

func serviceRenameCommand() *cobra.Command {
	command := &cobra.Command{Use: "rename <service> <new-name>", Short: "Rename a published service", Long: `Give a published service a new name. <service> is its name in pb service ls, or its id. The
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
			_, err = fmt.Fprintf(command.OutOrStdout(), "Renamed %s to %s.\n", found.FQDN, namesHere(command.Context()).BrowserHost(renamed.FQDN))
			return err
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func serviceTargetCommand() *cobra.Command {
	command := &cobra.Command{Use: "target <service> <ip|host>", Short: "Change the address of a published host", Long: `Point a published host at another IP address or DNS name on its machine's network.
<service> is <name>.<machine> or its id. Its name, its 127.100.128.x address, who may
reach it and the ports you added stay; the other ports are found again.`, Example: "  pb service target nas.homelab 192.168.1.40",
		Args: commandArgs(cobra.ExactArgs(2)), RunE: func(command *cobra.Command, args []string) error {
			target, err := parseServiceTarget(args[1])
			if err != nil {
				return err
			}
			if target.kind != wire.KindHost {
				return localArgumentError("say an IP address or a DNS name, such as 192.168.1.40 or nas.example.test")
			}
			client, err := backendClient(actionContext(command, args))
			if err != nil {
				return err
			}
			found, err := resolveService(command.Context(), client, args[0])
			if err != nil {
				return err
			}
			if found.Kind != wire.KindHost {
				return localArgumentError("only a published host has an address to change; publish a port or a network again instead")
			}
			changed, err := client.ChangeServiceTarget(command.Context(), found.ID, target.target)
			if err != nil {
				return friendlyCommandError(err)
			}
			if wantsJSON(command) {
				return writeJSON(command.OutOrStdout(), changed)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "%s is now at %s.\n", namesHere(command.Context()).BrowserHost(changed.FQDN), changed.Target)
			return err
		}}
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func serviceUnpublishCommand() *cobra.Command {
	command := &cobra.Command{Use: "unpublish <service>", Short: "Remove a published service", Long: `Remove a published service. <service> is its name in pb service ls, or its id. Its address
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

// servicePortsCommand adds and removes ports of a published LAN host or network.
func servicePortsCommand() *cobra.Command {
	ports := &cobra.Command{Use: "ports", Short: "Add or remove the ports of a published LAN service", Long: `A published host's address listens on the ports the service lists: the ones you gave, the ones
found on the host when it was published, and the ones it announced. Add the port an app uses with
pb service ports add; remove one with pb service ports remove. Access rules decide who may connect.
<service> is its name in pb service ls, or its id.`}
	for _, add := range []bool{true, false} {
		verb, short := "remove", "Stop a published service opening these ports"
		if add {
			verb, short = "add", "Make a published service open these ports"
		}
		command := &cobra.Command{Use: verb + " <service> <port>...", Short: short, Long: short + ". Ports are numbers from 1 to 65535, with /udp for a UDP port; the service keeps its other ports. <service> is its name in pb service ls, or its id, and it must be a LAN host or network service.",
			Example: "  pb service ports " + verb + " nas.homelab 5000 53/udp", Args: commandArgs(cobra.MinimumNArgs(2)), RunE: func(command *cobra.Command, args []string) error {
				list, err := canonicalPorts(strings.Join(args[1:], ","))
				if err != nil {
					return err
				}
				client, err := backendClient(actionContext(command, args))
				if err != nil {
					return err
				}
				found, err := resolveService(command.Context(), client, args[0])
				if err != nil {
					return err
				}
				var add, remove []string
				if verb == "add" {
					add = strings.Split(list, ",")
				} else {
					remove = strings.Split(list, ",")
				}
				changed, err := client.ChangeServicePorts(command.Context(), found.ID, add, remove)
				if err != nil {
					return friendlyCommandError(err)
				}
				if wantsJSON(command) {
					return writeJSON(command.OutOrStdout(), changed)
				}
				_, err = fmt.Fprintf(command.OutOrStdout(), "%s ports: %s.\n", serviceName(changed), strings.TrimPrefix(servicePortsText(changed), "ports "))
				return err
			}}
		command.Flags().Bool("json", false, "print JSON")
		ports.AddCommand(command)
	}
	return ports
}
