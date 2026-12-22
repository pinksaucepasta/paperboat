package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/prompt"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/spf13/cobra"
)

const publishRow = "publish"

// actionHomeServices lists every published service: Enter opens one, Ctrl+Y copies its address.
func actionHomeServices(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	return listScreen(command, "Services", "Loading services", func(ctx context.Context) ([]api.Service, error) {
		services, err := client.ListServices(ctx, "")
		return servicesHere(services, movedAddresses(ctx)), err
	},
		func(services []api.Service) selector.Options {
			return selector.Options{Title: "Services", Subtitle: "Hosts and ports your machines share. Ctrl+Y copies the address.", Items: serviceItems(services), Select: "open",
				Keys: []selector.Key{{Key: "ctrl+y", Action: "copy", Desc: "copy address"}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}}}
		},
		func(services []api.Service, selection selector.Result) error {
			if selection.Action == "refresh" {
				return nil
			}
			if selection.Item.ID == publishRow {
				return actionPublish(command, nil)
			}
			service := services[slices.IndexFunc(services, func(s api.Service) bool { return s.ID == selection.Item.ID })]
			switch {
			case selection.Action == "copy" && service.Kind != wire.KindSubnet:
				copyText(command, serviceAddress(service))
				return nil
			case service.Kind == wire.KindSubnet && !service.CanManage:
				return actionSubnetHosts(command, client, service)
			}
			return serviceMenu(command, client, service)
		})
}

// listScreen loads values, shows them as a menu and acts on the choice, again and again until the menu is left.
func listScreen[T any](command *cobra.Command, title, detail string, load func(context.Context) ([]T, error), menu func([]T) selector.Options, act func([]T, selector.Result) error) error {
	for {
		values, err := homeLoad(command, title, detail, load)
		if err != nil {
			return friendlyCommandError(err)
		}
		options := menu(values)
		options.Context, options.Stdin, options.Output = command.Context(), os.Stdin, command.ErrOrStderr()
		selection, err := homeDependenciesOf(command.Context()).menu(options)
		if err != nil {
			return err
		}
		if err = act(values, selection); errors.Is(err, selector.ErrInterrupted) {
			return err
		}
		if err != nil && !interactiveCanceled(err) {
			if err := showHomeFailure(command, err); err != nil {
				return err
			}
		}
	}
}

func serviceAddress(s api.Service) string {
	if s.Kind == wire.KindPort {
		return "https://" + s.FQDN
	}
	return s.Address
}

func serviceItems(services []api.Service) []selector.Item {
	items := make([]selector.Item, 0, len(services)+1)
	for _, s := range services {
		name, about := s.Name+"."+s.MachineAlias, facts(serviceAddress(s), servicePortsText(s))
		switch s.Kind {
		case wire.KindPort:
			about = serviceAddress(s)
			if s.Scope != wire.ScopeMachine {
				name = s.Name
			}
		case wire.KindSubnet:
			about = facts(s.Target, countOf(s.HostCount, "host"))
		}
		if !s.ReachableByYou {
			about = facts(about, "no access yet")
		}
		items = append(items, selector.Item{ID: s.ID, Title: name, Description: about, Search: "service " + s.Target + " " + s.FQDN + " " + strconv.Itoa(s.Port)})
	}
	return append(items, selector.Item{ID: publishRow, Title: "+ Publish a host or subnet", Description: "Something on a machine's network, such as a NAS", Search: "discover scan lan printer add", Action: true})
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
	case wire.KindPort:
		items = []selector.Item{{ID: "copy:" + serviceAddress(s), Title: "Copy address"}, {ID: "open:" + serviceAddress(s), Title: "Open in browser"}}
	case wire.KindSubnet:
		items = []selector.Item{{ID: "hosts", Title: "Hosts", Description: "Found on it, each with its own address"}}
	default:
		items = append(addressItems(s.Address, s.Ports), selector.Item{ID: "copy:https://" + s.FQDN, Title: "Copy browser address", Description: "https://" + s.FQDN})
	}
	if !s.CanManage {
		return items
	}
	if s.Kind == wire.KindHost {
		if s.MAC != "" {
			items = append(items, selector.Item{ID: "wake", Title: "Wake", Description: "Send Wake-on-LAN from " + s.MachineAlias})
		}
		items = append(items, selector.Item{ID: "ports", Title: "Add ports", Description: "Now: " + strings.TrimPrefix(servicePortsText(s), "ports ")})
	}
	return append(items,
		selector.Item{ID: "rename", Title: "Rename", Description: "The old address name stops working"},
		selector.Item{ID: "unpublish", Title: "Unpublish", Description: "It stops working for everyone"})
}

func serviceMenu(command *cobra.Command, client *api.Client, s api.Service) error {
	for {
		about := serviceTargetText(s)
		if s.Kind == wire.KindSubnet {
			about = s.Target
		}
		choice, err := chooseHomeActionIn(command, s.Name+"."+s.MachineAlias, about+" on "+s.MachineAlias, serviceMenuItems(s))
		if errors.Is(err, selector.ErrCanceled) {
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
	case "ports":
		ports, err := askText(command, "Ports to add, such as 5000, 8000-8100 or 53/udp", "", func(value string) error { _, err := canonicalPorts(value); return err })
		if err != nil {
			return s, false, err
		}
		return changedService(command, s, []string{"service", "ports", "add", s.ID, ports})
	case "rename":
		name, err := askText(command, "Rename "+s.Name, s.Name, nil)
		if err != nil {
			return s, false, err
		}
		return changedService(command, s, []string{"service", "rename", s.ID, name})
	case "unpublish":
		if err := confirmHomeAction(command, "Unpublish "+s.Name+"."+s.MachineAlias+"?", "Its address stops working for everyone at once."); err != nil {
			return s, false, err
		}
		return s, true, runHomeResult(command, []string{"service", "unpublish", s.ID})
	}
	return s, false, errors.New("unknown service action")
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

func askText(command *cobra.Command, title, initial string, validate func(string) error) (string, error) {
	return homeDependenciesOf(command.Context()).promptText(prompt.TextOptions{Title: title, Initial: initial, Stdin: os.Stdin, Context: command.Context(), Output: command.ErrOrStderr(), Validate: func(value string) error {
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
	err := listScreen(command, "Hosts", "Loading hosts", func(ctx context.Context) ([]api.SubnetHost, error) {
		hosts, err := client.SubnetHosts(ctx, subnet.ID)
		return subnetHostsHere(subnet.ID, hosts, movedAddresses(ctx)), err
	},
		func(hosts []api.SubnetHost) selector.Options {
			items := make([]selector.Item, 0, len(hosts)+1)
			for _, h := range hosts {
				items = append(items, selector.Item{ID: h.IP, Title: cmp.Or(h.Name, h.IP), Description: facts(h.Address, servicePortsText(api.Service{Ports: h.Ports, PortsChecking: h.PortsChecking})), Search: h.IP})
			}
			items = append(items, selector.Item{ID: add, Title: "+ Add a host by its address", Description: "One in " + subnet.Target, Action: true})
			return selector.Options{Title: "Hosts of " + subnet.Name + "." + subnet.MachineAlias, Subtitle: "Ctrl+Y copies the address", Items: items, Select: "open",
				Keys: []selector.Key{{Key: "ctrl+y", Action: "copy", Desc: "copy address"}, {Key: "ctrl+r", Action: "refresh", Desc: "refresh"}}}
		},
		func(hosts []api.SubnetHost, selection selector.Result) error {
			if selection.Action == "refresh" {
				return nil
			}
			if selection.Item.ID == add {
				ip, err := askText(command, "Address in "+subnet.Target, "", nil)
				if err != nil {
					return err
				}
				_, err = homeLoad(command, "Hosts", "Adding "+ip, func(ctx context.Context) (api.SubnetHost, error) { return client.AddSubnetHost(ctx, subnet.ID, ip) })
				return friendlyCommandError(err)
			}
			host := hosts[slices.IndexFunc(hosts, func(h api.SubnetHost) bool { return h.IP == selection.Item.ID })]
			if selection.Action == "copy" {
				copyText(command, host.Address)
				return nil
			}
			choice, err := chooseHomeActionIn(command, cmp.Or(host.Name, host.IP), host.IP+" on "+subnet.MachineAlias, addressItems(host.Address, host.Ports))
			if err != nil {
				return err
			}
			_, err = runAddressAction(command, choice.ID)
			return err
		})
	if errors.Is(err, selector.ErrCanceled) {
		return nil
	}
	return err
}

// actionPublish scans a machine's network and publishes what is picked or typed.
func actionPublish(command *cobra.Command, machine *api.UserMachine) error {
	if machine == nil {
		view, err := waitForHome(command, homeDataFor(command), "Publish")
		if err != nil {
			return friendlyCommandError(err)
		}
		view.machines = slices.DeleteFunc(view.machines, func(m api.UserMachine) bool { return !m.Online || !m.CanManage })
		choice, err := chooseIn(command, selector.Options{Title: "Publish through which machine?", Subtitle: "It must be on the same network as the host", Items: machineItems(command.Context(), view), Empty: "No machine you manage is online."})
		if err != nil {
			return err
		}
		machine = &view.machines[slices.IndexFunc(view.machines, func(m api.UserMachine) bool { return "machine:"+m.ID == choice.ID })]
	}
	var found api.Discovered
	subtitle := "Pick a host, or type an address, a DNS name or a subnet such as 192.168.1.0/24"
	text, err := runHomeCapture(command, []string{"discover", machine.ID, "--json"})
	if interactiveCanceled(err) {
		return err
	}
	if err = cmp.Or(err, json.Unmarshal([]byte(text), &found)); err != nil { // a host can still be typed
		subtitle = "The scan did not finish. Type an address, a DNS name or a subnet such as 192.168.1.0/24"
	}
	choice, err := chooseIn(command, selector.Options{Title: "Publish through " + machine.Alias, Subtitle: subtitle, Items: neighborItems(found), Typed: publishTypedRows, Empty: "No unpublished host found. Type its address."})
	if err != nil {
		return err
	}
	args := []string{"service", "publish", machine.ID, choice.ID}
	if target, err := parseServiceTarget(choice.ID); err == nil && target.kind == wire.KindPort {
		name, err := askText(command, "Name for port "+choice.ID, "", nil)
		if err != nil {
			return err
		}
		args = append(args, "--name", name)
	}
	published, _, err := changedService(command, api.Service{}, args)
	if err != nil {
		return err
	}
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	selector.SetNotice("Published. Only you can reach it until an access rule allows others.")
	return serviceMenu(command, client, published)
}

func neighborItems(found api.Discovered) []selector.Item {
	var items []selector.Item
	for _, n := range found.Items {
		if n.PublishedServiceID != "" {
			continue
		}
		title, ip := n.IP, ""
		if len(n.Names) > 0 {
			title, ip = n.Names[0], n.IP
		}
		items = append(items, selector.Item{ID: n.IP, Title: title, Description: facts(ip, n.Vendor), Search: n.MAC})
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

const exitOff = "off"

// actionHomeExit picks the machine this computer's browser traffic goes through.
func actionHomeExit(command *cobra.Command) error {
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	var status exitnode.Status
	return listScreen(command, "Exit node", "Loading exit nodes", func(ctx context.Context) ([]api.MachineServicesMachine, error) {
		background := *command
		background.SetContext(ctx)
		if status, err = exitNodeStatus(&background, nil); err != nil {
			return nil, err
		}
		status = onThisComputer(ctx, status)
		machines, err := client.MachineServices(ctx)
		return slices.DeleteFunc(machines, func(m api.MachineServicesMachine) bool { return !m.ExitNode }), err
	}, func(machines []api.MachineServicesMachine) selector.Options {
		return selector.Options{Title: "Exit node", Subtitle: status.Line, Items: exitItems(machines, status), Selected: cmp.Or(status.MachineID, exitOff), Select: "use"}
	}, func(_ []api.MachineServicesMachine, selection selector.Result) error {
		if selection.Item.ID == exitOff {
			return runHomeResult(command, []string{"exit", "off"})
		}
		return runHomeResult(command, []string{"exit", "use", selection.Item.ID})
	})
}

func exitItems(machines []api.MachineServicesMachine, status exitnode.Status) []selector.Item {
	off := selector.Item{ID: exitOff, Title: "No exit node", Description: "Use this computer's own network"}
	if status.State == exitnode.Off {
		off.Description = "In use"
	}
	items := []selector.Item{off}
	for _, m := range machines {
		about := "For browsers and apps that use the system proxy"
		if m.MachineID == status.MachineID {
			about = map[exitnode.State]string{exitnode.Active: "In use", exitnode.Offline: "In use, but offline: browsing is blocked"}[status.State]
		}
		items = append(items, selector.Item{ID: m.MachineID, Title: m.Alias, Description: about})
	}
	return items
}
