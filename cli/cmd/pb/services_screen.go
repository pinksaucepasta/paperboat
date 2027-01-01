package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

const publishRow = "publish"

// actionHomeServices lists every published service: Enter opens one, Ctrl+Y copies its address.
func actionHomeServices(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	return listScreen[[]api.Service]{
		id: "services", title: "Services", detail: "Loading services", pick: true,
		load: func(ctx context.Context) ([]api.Service, error) {
			services, err := client.ListServices(ctx, "")
			return servicesHere(services, movedAddresses(ctx), namesHere(ctx)), err
		},
		menu: func(services []api.Service) selector.Options {
			return selector.Options{Title: "Services", Subtitle: "Hosts and ports your machines share. Ctrl+Y copies the address.", Items: serviceItems(services), Select: "open",
				Keys: []selector.Key{{Key: "ctrl+y", Action: "copy", Desc: "copy address", Row: true}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}}}
		},
		act: func(services []api.Service, selection selector.Result) error {
			switch selection.Item.ID {
			case namePortRow:
				return actionNamePort(command, nil)
			case publishRow:
				return actionPublish(command, nil)
			}
			index := slices.IndexFunc(services, func(s api.Service) bool { return s.ID == selection.Item.ID })
			if index < 0 {
				return selector.ErrCanceled
			}
			service := services[index]
			switch {
			case selection.Action == "copy" && service.Kind != wire.KindSubnet:
				copyText(command, serviceAddress(service))
				return selector.ErrCanceled
			case service.Kind == wire.KindSubnet && !service.CanManage:
				return actionSubnetHosts(command, client, service)
			}
			return serviceMenu(command, client, service)
		},
	}.run(command)
}

func serviceAddress(s api.Service) string {
	if browserOnly(s) {
		return "https://" + s.FQDN
	}
	return s.Address
}

func serviceItems(services []api.Service) []selector.Item {
	items := make([]selector.Item, 0, len(services)+1)
	for _, s := range services {
		name, about := serviceName(s), facts(serviceAddress(s), servicePortsText(s))
		switch s.Kind {
		case wire.KindPort, wire.KindHostPort:
			about = serviceAddress(s)
		case wire.KindSubnet:
			about = facts(s.Target, countOf(s.HostCount, "host"))
		}
		if !s.ReachableByYou {
			about = facts(about, "no access yet")
		}
		items = append(items, selector.Item{ID: s.ID, Title: name, Description: about, Search: "service " + s.Target + " " + s.FQDN + " " + strconv.Itoa(s.Port)})
	}
	return append(items,
		selector.Item{ID: namePortRow, Title: "+ Name a port", Description: "An app on a machine gets its own address, such as app.homelab", Search: "local name private access app add", Action: true},
		selector.Item{ID: publishRow, Title: "+ Publish a host or subnet", Description: "Something on a machine's network, such as a NAS", Search: "discover scan lan printer add", Action: true})
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// addressItems are what one click does with an address: copy it, and copy or open what fits its ports.
func addressItems(address, ports string) []selector.Item {
	items := []selector.Item{{ID: "copy:" + address, Title: "Copy address", Description: address + ", works in every app"}}
	for _, line := range connectLines(address, ports) {
		if link, ok := strings.CutPrefix(line, "open http"); ok {
			items = append(items, selector.Item{ID: "open:http" + link, Title: "Open http" + link, Description: "In your browser"})
			continue
		}
		items = append(items, selector.Item{ID: "copy:" + line, Title: line, Description: "Copy this command"})
	}
	return items
}

func serviceMenuItems(s api.Service) []selector.Item {
	var items []selector.Item
	switch s.Kind {
	case wire.KindPort, wire.KindHostPort:
		items = []selector.Item{{ID: "copy:" + serviceAddress(s), Title: "Copy address"}, {ID: "open:" + serviceAddress(s), Title: "Open in browser"}}
	case wire.KindSubnet:
		items = []selector.Item{{ID: "hosts", Title: "Hosts", Description: "Found on it, each with its own address"}}
	default:
		items = append(addressItems(s.Address, string(s.Ports)), selector.Item{ID: "copy:https://" + s.FQDN, Title: "Copy browser address", Description: "https://" + s.FQDN})
	}
	if s.Kind == wire.KindHost && s.CanMaintain {
		items = append(items, selector.Item{ID: namePortRow, Title: "Name a port", Description: "An app on it gets its own address"})
	}
	if s.Kind == wire.KindHost && s.MAC != "" { // whoever sees the host may wake it
		items = append(items, selector.Item{ID: "wake", Title: "Wake", Description: "Send Wake-on-LAN from " + s.MachineAlias})
	}
	if !s.CanMaintain {
		return items
	}
	if s.Kind == wire.KindHost {
		items = append(items, selector.Item{ID: "ports", Title: "Add ports", Description: "Now: " + strings.TrimPrefix(servicePortsText(s), "ports ")})
	}
	return append(items,
		selector.Item{ID: "rename", Title: "Rename", Description: "The old address name stops working"},
		selector.Item{ID: "unpublish", Title: "Unpublish", Description: "It stops working for everyone"})
}

// serviceMenu is everything one service can do. It returns ErrCanceled when it was left without a change.
func serviceMenu(command *cobra.Command, client *api.Client, s api.Service) error {
	before := s
	for {
		about := serviceTargetText(s)
		if s.Kind == wire.KindSubnet {
			about = s.Target
		}
		choice, err := chooseHomeActionIn(command, serviceName(s), about+" on "+s.MachineAlias, serviceMenuItems(s))
		if errors.Is(err, selector.ErrCanceled) && (s.Name != before.Name || s.Ports != before.Ports) {
			return nil
		}
		if err != nil {
			return err
		}
		next, gone, err := runServiceAction(command, client, s, choice.ID)
		if errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		} else if err == nil && gone {
			return nil
		}
		s = next
	}
}

// runServiceAction does one action and returns the service as it is afterwards, and whether it is gone.
func runServiceAction(command *cobra.Command, client *api.Client, s api.Service, action string) (api.Service, bool, error) {
	if done, err := runAddressAction(command, action); done {
		return s, false, err
	}
	switch action {
	case "hosts":
		return s, false, actionSubnetHosts(command, client, s)
	case "wake":
		return s, false, runHomeResult(command, []string{"wake", s.ID})
	case namePortRow:
		port, err := askText(command, "Port of the app on "+s.Name, "", "", func(value string) error {
			if portTypedRows(value) == nil {
				return errors.New("type a port from 1 to 65535")
			}
			return nil
		})
		if err != nil {
			return s, false, err
		}
		number, _ := strconv.Atoi(strings.TrimSpace(port))
		return s, false, namePort(command, client, api.UserMachine{ID: s.MachineID, Alias: serviceName(s)}, number, s.ID)
	case "ports":
		ports, err := askText(command, "Ports to add, such as 5000, 8000-8100 or 53/udp", "", "", func(value string) error { _, err := canonicalPorts(value); return err })
		if err != nil {
			return s, false, err
		}
		return changedService(command, s, []string{"service", "ports", "add", s.ID, ports})
	case "rename":
		name, err := askText(command, "Rename "+s.Name, "", s.Name, nil)
		if err != nil {
			return s, false, err
		}
		return changedService(command, s, []string{"service", "rename", s.ID, name})
	case "unpublish":
		if err := confirmHomeAction(command, "Unpublish "+serviceName(s)+"?", unpublishNote(s)); err != nil {
			return s, false, err
		}
		return s, true, runHomeResult(command, []string{"service", "unpublish", s.ID})
	}
	return s, false, errors.New("unknown service action")
}

func unpublishNote(s api.Service) string {
	note := "Its address stops working for everyone at once."
	if s.AppCount > 0 {
		note += " So does " + countOf(s.AppCount, "app") + " on it."
	}
	return note
}

// changedService runs a command that answers with the service as it is now.
func changedService(command *cobra.Command, before api.Service, args []string) (api.Service, bool, error) {
	text, err := runHomeCapture(command, append(args, "--json"))
	if err != nil {
		return before, false, err
	}
	var after api.Service
	if err := json.Unmarshal([]byte(text), &after); err != nil {
		return before, false, fmt.Errorf("read the changed service: %w", err)
	}
	after.Address = before.Address // the one this computer uses (movedAddresses)
	selector.SetNotice("Saved.")
	return after, false, nil
}

func askText(command *cobra.Command, title, about, initial string, validate func(string) error) (string, error) {
	return homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: title, Description: about, Initial: initial, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("type a value")
		}
		if validate != nil {
			return validate(value)
		}
		return nil
	}})
}

// runAddressAction does the copy and open rows of addressItems.
func runAddressAction(command *cobra.Command, action string) (bool, error) {
	kind, value, _ := strings.Cut(action, ":")
	switch kind {
	case "copy":
		copyText(command, value)
		return true, nil
	case "open":
		err := hostDependenciesOf(command.Context()).openBrowser(value)
		if err == nil {
			selector.SetNotice("Opened in your browser.")
		}
		return true, err
	}
	return false, nil
}

func actionSubnetHosts(command *cobra.Command, client *api.Client, subnet api.Service) error {
	const add = "add"
	name := serviceName(subnet)
	return listScreen[[]api.SubnetHost]{
		id: "hosts/" + subnet.ID, title: "Hosts of " + name, detail: "Loading hosts", pick: true,
		load: func(ctx context.Context) ([]api.SubnetHost, error) {
			hosts, err := client.SubnetHosts(ctx, subnet.ID)
			return subnetHostsHere(subnet.ID, hosts, movedAddresses(ctx)), err
		},
		menu: func(hosts []api.SubnetHost) selector.Options {
			items := make([]selector.Item, 0, len(hosts)+1)
			for _, h := range hosts {
				items = append(items, selector.Item{ID: h.IP, Title: cmp.Or(h.Name, h.IP), Description: facts(h.Address, servicePortsText(api.Service{Ports: h.Ports, PortsChecking: h.PortsChecking})), Search: h.IP})
			}
			items = append(items, selector.Item{ID: add, Title: "+ Add a host by its address", Description: "One in " + subnet.Target, Action: true})
			return selector.Options{Title: "Hosts of " + name, Subtitle: "Ctrl+Y copies the address", Items: items, Select: "open",
				Keys: []selector.Key{{Key: "ctrl+y", Action: "copy", Desc: "copy address", Row: true}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}}}
		},
		act: func(hosts []api.SubnetHost, selection selector.Result) error {
			if selection.Item.ID == add {
				return addSubnetHost(command, client, subnet, len(hosts) == 0)
			}
			index := slices.IndexFunc(hosts, func(h api.SubnetHost) bool { return h.IP == selection.Item.ID })
			if index < 0 {
				return selector.ErrCanceled
			}
			host := hosts[index]
			action := "copy:" + host.Address
			if selection.Action != "copy" {
				choice, _, err := pickIn(command, selector.Options{Title: cmp.Or(host.Name, host.IP), Subtitle: host.IP + " on " + subnet.MachineAlias, Items: addressItems(host.Address, string(host.Ports))})
				if err != nil {
					return err
				}
				action = choice.ID
			}
			_, err := runAddressAction(command, action)
			return cmp.Or(err, selector.ErrCanceled) // the hosts are as they were
		},
	}.run(command)
}

func addSubnetHost(command *cobra.Command, client *api.Client, subnet api.Service, first bool) error {
	about := ""
	if first {
		about = "No host was found on " + subnet.Name + " yet. Type the address of one."
	}
	ip, err := askText(command, "Address in "+subnet.Target, about, "", nil)
	if err != nil {
		return err
	}
	return friendlyCommandError(homeLoading(command, "Hosts", "Adding "+ip, func(ctx context.Context) error {
		_, err := client.AddSubnetHost(ctx, subnet.ID, ip)
		return err
	}))
}

// actionPublish scans a machine's network and publishes what is picked or typed.
func actionPublish(command *cobra.Command, machine *api.UserMachine) error {
	machine, err := managedMachine(command, machine, selector.Options{Title: "Publish through which machine?", Subtitle: "It must be on the same network as the host",
		Empty: "No machine you manage is online, so there is no network to publish from. Start one, or add one with pb machine add."}, func(m api.UserMachine) bool { return m.Online && m.CanManage })
	if err != nil {
		return err
	}
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	scan := startNetworkScan(command, client, machine.ID)
	defer scan.stop()
	choice, err := chooseIn(command, selector.Options{
		Title: "Publish through " + machine.Alias, Subtitle: scan.subtitle(), FreshSubtitle: scan.subtitle, Typed: publishTypedRows, Empty: "No unpublished host found. Type its address.", Select: "publish",
		Busy:       func() string { return scan.busy(machine.Alias) },
		RefreshNow: true, RefreshEvery: 100 * time.Millisecond, // the spinner's pace; it only reads what the scan has found
		Refresh: func(context.Context) ([]selector.Item, error) { return neighborItems(scan.found.get().Discovered), nil },
	})
	if err != nil {
		return err
	}
	target, err := parseServiceTarget(choice.ID)
	if err != nil {
		return err
	}
	if target.kind == wire.KindPort {
		return namePort(command, client, *machine, target.port, "")
	}
	var host api.Neighbor
	found := scan.found.get().Items
	if index := slices.IndexFunc(found, func(n api.Neighbor) bool { return n.IP == target.target }); index >= 0 {
		host = found[index]
	}
	name, err := askServiceName(command, "Name for "+target.target, defaultServiceName(target, host.Names))
	if err != nil {
		return err
	}
	args := []string{"service", "publish", machine.ID, target.target, "--name", name}
	if ports := announcedPorts(host); ports != "" {
		args = append(args, "--ports", ports)
	}
	if target.kind == wire.KindHost {
		if args, err = chooseServiceScope(command, client, args, name, machine.Alias, "top-level", "machine"); err != nil {
			return err
		}
	}
	return publishAndOpen(command, client, args)
}

// networkScan looks for hosts on a machine's network while the publish screen is already open.
type networkScan struct {
	found latest[scanResult]
	stop  context.CancelFunc
}

type scanResult struct {
	api.Discovered
	done bool
	err  error
}

// startNetworkScan shows what the machine found in the last 24 hours first, then what it sees now.
func startNetworkScan(command *cobra.Command, client *api.Client, machineID string) *networkScan {
	ctx, stop := context.WithCancel(command.Context())
	scan := &networkScan{stop: stop}
	parent := *command
	parent.SetContext(ctx)
	go func() {
		if before, err := client.Discovered(ctx, machineID); err == nil {
			scan.found.set(ctx, scanResult{Discovered: before})
		}
		output := &homeOutput{}
		result := scanResult{done: true}
		result.err = runHomeChild(ctx, &parent, []string{"discover", machineID, "--json"}, strings.NewReader(""), output, io.Discard)
		if result.err == nil {
			result.err = json.Unmarshal([]byte(output.String()), &result.Discovered)
		}
		if result.err != nil { // a host can still be typed, or picked from the last scan
			result.Discovered = scan.found.get().Discovered
			if ctx.Err() == nil {
				observeHomeFailure(&parent, result.err)
			}
		}
		scan.found.set(ctx, result)
	}()
	return scan
}

func (s *networkScan) busy(alias string) string {
	if s.found.get().done {
		return ""
	}
	return "Looking for hosts on " + alias + "'s network"
}

func (s *networkScan) subtitle() string {
	if s.found.get().err != nil {
		return "The scan did not finish. Type an address, a DNS name or a subnet such as 192.168.1.0/24"
	}
	return "Pick a host, or type an address, a DNS name or a subnet such as 192.168.1.0/24"
}

func neighborItems(found api.Discovered) []selector.Item {
	var items []selector.Item
	for _, n := range found.Items {
		if n.IP == "" || n.PublishedServiceID != "" {
			continue
		}
		maker := n.Vendor
		if strings.HasPrefix(n.Name, maker) {
			maker = ""
		}
		ports := announcedPorts(n)
		if ports != "" {
			ports = "ports " + ports
		}
		by := strings.Join(n.Sources, ", ")
		if by != "" {
			by = "found by " + by
		}
		items = append(items, selector.Item{ID: n.IP, Title: n.Name, Description: facts(n.IP, maker, ports, n.MAC, by)})
	}
	return items
}

func publishTypedRows(value string) []selector.Item {
	target, err := parseServiceTarget(value)
	if err != nil {
		return nil
	}
	about := "One host"
	switch target.kind {
	case wire.KindPort:
		return []selector.Item{{ID: strconv.Itoa(target.port), Title: "Publish port " + strconv.Itoa(target.port), Description: "An app on the machine itself, by name", Action: true}}
	case wire.KindSubnet:
		about = "Every host in it"
	}
	return []selector.Item{{ID: target.target, Title: "Publish " + target.target, Description: about, Action: true}}
}

const (
	exitOff   = "off"
	exitOffer = "offer"
	exitStop  = "stop"
)

// actionHomeExit picks the machine this computer's browser traffic goes through.
func actionHomeExit(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	self := ownMachineID()
	return listScreen[exitRows]{
		id: "exit", title: "Exit node", detail: "Loading exit nodes",
		load: func(ctx context.Context) (rows exitRows, err error) {
			background := *command
			background.SetContext(ctx)
			var group sync.WaitGroup
			var statusErr error
			group.Go(func() {
				if rows.status, statusErr = exitNodeStatus(&background, nil); statusErr == nil {
					rows.status = onThisComputer(ctx, rows.status)
				}
			})
			machines, err := client.MachineServices(ctx)
			group.Wait()
			rows.machines = slices.DeleteFunc(machines, func(m api.MachineServicesMachine) bool { return !slices.Contains(m.ExitWorkspaces, client.Workspace()) })
			return rows, cmp.Or(statusErr, err)
		},
		menu: func(rows exitRows) selector.Options {
			return selector.Options{Title: "Exit node", Subtitle: rows.status.Line, Items: exitItems(rows.machines, rows.status, self), Selected: cmp.Or(rows.status.MachineID, exitOff), Select: "use",
				Empty: "None of your machines is offered as an exit node. Offer one with pb exit offer MACHINE."}
		},
		act: func(_ exitRows, selection selector.Result) error {
			switch id := selection.Item.ID; id {
			case exitOff:
				return runHomeResult(command, []string{"exit", "off"})
			case exitOffer, exitStop:
				return runHomeResult(command, []string{"exit", id, self})
			}
			return runHomeResult(command, []string{"exit", "use", selection.Item.ID})
		},
	}.run(command)
}

type exitRows struct {
	status   exitnode.Status
	machines []api.MachineServicesMachine // offered in the active workspace
}

// exitItems lists the machines offered as an exit node and the way back to none. The machine in use stays listed when
// it is not offered any more. self is this computer, which the last row offers or stops offering; without it (not
// added yet) there is nothing to list when none is offered or in use.
func exitItems(machines []api.MachineServicesMachine, status exitnode.Status, self string) []selector.Item {
	offered := slices.ContainsFunc(machines, func(m api.MachineServicesMachine) bool { return m.MachineID == self })
	machines = slices.DeleteFunc(slices.Clone(machines), func(m api.MachineServicesMachine) bool { return m.MachineID == self && m.MachineID != status.MachineID })
	if status.MachineID != "" && !slices.ContainsFunc(machines, func(m api.MachineServicesMachine) bool { return m.MachineID == status.MachineID }) {
		machines = append(machines, api.MachineServicesMachine{MachineID: status.MachineID, Alias: cmp.Or(status.Machine, status.MachineID)})
	}
	if len(machines) == 0 && self == "" {
		return nil
	}
	off := selector.Item{ID: exitOff, Title: "No exit node", Description: "Use this computer's own network"}
	if status.State == exitnode.Off {
		off.Description = "This computer uses its own network"
	}
	items := []selector.Item{off}
	for _, m := range machines {
		about := "For browsers and apps that use the system proxy"
		if m.MachineID == status.MachineID {
			about = map[exitnode.State]string{exitnode.Active: "In use", exitnode.Offline: "In use, but offline: browsing is blocked", exitnode.NotAllowed: "In use, but not offered to you any more: browsing is blocked",
				exitnode.SignInDue: "In use, but your company sign-in has run out: browsing is blocked until you sign in again"}[status.State]
		}
		items = append(items, selector.Item{ID: m.MachineID, Title: m.Alias, Description: about})
	}
	switch {
	case self == "":
	case offered:
		items = append(items, selector.Item{ID: exitStop, Group: "This computer", Title: "Stop offering this computer", Description: "Offered now; whoever browses through it is blocked at once", Action: true})
	default:
		items = append(items, selector.Item{ID: exitOffer, Group: "This computer", Title: "Offer this computer as an exit node", Description: "Your other devices can browse through it", Action: true})
	}
	return items
}
