package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

const namePortRow = "name-port"

// usualApps is what usually listens on a port. The console suggests the same names.
var usualApps = map[int]string{
	22: "ssh", 80: "web", 443: "web", 445: "smb", 1883: "mqtt", 2283: "immich", 3306: "mysql", 3389: "rdp", 5432: "postgres", 5900: "vnc",
	6379: "redis", 8096: "jellyfin", 8123: "home-assistant", 8384: "syncthing", 11434: "ollama", 27017: "mongodb", 32400: "plex",
}

// actionNamePort gives a port of a machine an address of its own, such as https://app.homelab.<domain>.
func actionNamePort(command *cobra.Command, machine *api.UserMachine) error {
	machine, err := managedMachine(command, machine, selector.Options{Title: "Name a port of which machine?", Subtitle: "The machine the app runs on",
		Empty: "You manage no machine yet. Add one with pb machine add."}, func(m api.UserMachine) bool { return m.CanMaintain })
	if err != nil {
		return err
	}
	client, err := homeDependenciesOf(command.Context()).backend(command)
	if err != nil {
		return err
	}
	var listening []selector.Item
	err = homeLoading(command, "Name a port", "Looking for apps on "+machine.Alias, func(ctx context.Context) error {
		machines, err := client.MachineServices(ctx)
		if err != nil {
			observeHomeFailure(command, err) // a port can still be typed
			return ctx.Err()
		}
		listening = listeningItems(lanroute.InWorkspace(machines, cmp.Or(client.Workspace(), "personal")), machine.ID)
		return nil
	})
	if err != nil {
		return err
	}
	choice, err := chooseIn(command, selector.Options{Title: "Name a port of " + machine.Alias, Subtitle: "Pick an app that is running, or type its port", Items: listening, Typed: portTypedRows,
		Empty: "No running app was found. Type its port.", Select: "name"})
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(choice.ID)
	if err != nil {
		return err
	}
	return namePort(command, client, *machine, port, "")
}

// managedMachine is machine, or the one picked of those fits allows.
func managedMachine(command *cobra.Command, machine *api.UserMachine, options selector.Options, fits func(api.UserMachine) bool) (*api.UserMachine, error) {
	if machine != nil {
		return machine, nil
	}
	view, err := waitForHome(command, homeDataFor(command), options.Title)
	if err != nil {
		return nil, friendlyCommandError(err)
	}
	view.machines = slices.DeleteFunc(slices.Clone(view.machines), func(m api.UserMachine) bool { return !fits(m) })
	options.Items = machineItems(command.Context(), view)
	choice, _, err := pickIn(command, options)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(view.machines, func(m api.UserMachine) bool { return "machine:"+m.ID == choice.ID })
	if index < 0 {
		return nil, selector.ErrCanceled
	}
	return &view.machines[index], nil
}

// listeningItems are the ports something listens on, once each: the apps known by their port first.
func listeningItems(machines []api.MachineServicesMachine, machineID string) []selector.Item {
	index := slices.IndexFunc(machines, func(m api.MachineServicesMachine) bool { return m.MachineID == machineID })
	if index < 0 {
		return nil
	}
	named := map[int]string{}
	for _, name := range machines[index].PortNames {
		named[name.Port] = name.Name
	}
	var ports []int
	for _, service := range machines[index].Services {
		ports = append(ports, service.Port)
	}
	slices.SortFunc(ports, func(a, b int) int {
		if known := usualApps[a] != ""; known != (usualApps[b] != "") {
			if known {
				return -1
			}
			return 1
		}
		return a - b
	})
	var items []selector.Item
	for _, port := range slices.Compact(ports) {
		about := usualApps[port]
		if name := named[port]; name != "" {
			about = "named " + name
		}
		items = append(items, selector.Item{ID: strconv.Itoa(port), Title: strconv.Itoa(port), Description: about})
	}
	return items
}

func portTypedRows(value string) []selector.Item {
	if target, err := parseServiceTarget(value); err != nil || target.kind != wire.KindPort {
		return nil
	}
	return publishTypedRows(value)
}

// namePort asks for the name and the address to show, then opens the new service. The port is one of the machine, or of its published
// host on (an ID), whose name machine.Alias then is.
func namePort(command *cobra.Command, client *api.Client, machine api.UserMachine, port int, on string) error {
	number := strconv.Itoa(port)
	name, err := askServiceName(command, "Name for port "+number, cmp.Or(usualApps[port], "app-"+number))
	if err != nil {
		return err
	}
	args, scopes := []string{"service", "publish", machine.ID, number, "--name", name}, []string{"machine", "top-level", "all-machines"}
	if on != "" {
		args, scopes = append(args, "--on", on), scopes[:2]
	}
	args, err = chooseServiceScope(command, client, args, name, machine.Alias, scopes...)
	if err != nil {
		return err
	}
	return publishAndOpen(command, client, args)
}

// chooseServiceScope asks which address to show for name, of the --scope words in scopes, and adds the choice to a pb service publish.
func chooseServiceScope(command *cobra.Command, client *api.Client, args []string, name, alias string, scopes ...string) ([]string, error) {
	names := namesHereOr(command.Context(), client)
	if names.Canonical() == "" {
		return args, nil
	}
	under := func(host string) string { return "https://" + names.BrowserHost(host+"."+names.Canonical()) }
	rows := map[string]selector.Item{
		"machine":      {Title: under(name + "." + alias), Description: "Under " + alias},
		"top-level":    {Title: under(name), Description: "Short name; in a team only admins can set it"},
		"all-machines": {Title: under(name + ".<machine>"), Description: "On every machine; in a team only admins can set it"},
	}
	var items []selector.Item
	for _, scope := range scopes {
		item := rows[scope]
		item.ID = scope
		items = append(items, item)
	}
	choice, err := chooseHomeActionIn(command, "Address of "+name, "Only you can open it until an access rule allows others", items)
	if err != nil {
		return nil, err
	}
	return append(args, "--scope", choice.ID), nil
}

func askServiceName(command *cobra.Command, title, initial string) (string, error) {
	name, err := askText(command, title, "", initial, func(value string) error {
		if !wire.ValidPortName(strings.ToLower(strings.TrimSpace(value))) {
			return errors.New("use letters, numbers and dashes, and at least one letter")
		}
		return nil
	})
	return strings.ToLower(strings.TrimSpace(name)), err
}

// publishAndOpen runs a pb service publish and shows what one can do with the new service.
func publishAndOpen(command *cobra.Command, client *api.Client, args []string) error {
	published, _, err := changedService(command, api.Service{}, args)
	if err != nil {
		return err
	}
	selector.SetNotice("Published. Only you can reach it until an access rule allows others.")
	if err := serviceMenu(command, client, published); !errors.Is(err, selector.ErrCanceled) {
		return err
	}
	return nil // it is published, whatever its menu was left with
}

// actionFrontDesk changes where the names of a machine go that no service has.
func actionFrontDesk(command *cobra.Command, client *api.Client, machine api.UserMachine) error {
	desk, err := homeLoad(command, "Front desk", "Loading the front desk", func(ctx context.Context) (api.FrontDesk, error) {
		return client.GetFrontDesk(ctx, machine.ID)
	})
	if err != nil {
		return friendlyCommandError(err)
	}
	value, err := askText(command, "Front desk of "+machine.Alias, "Addresses of "+machine.Alias+" that match no service open this port, usually a reverse proxy. Type a port and http or https.",
		strconv.Itoa(desk.Port)+" "+desk.Scheme, func(value string) error {
			fields := strings.Fields(value)
			if len(fields) > 2 {
				return errors.New("type a port and http or https, such as 443 https")
			}
			_, err := parseFrontDesk(fields)
			return err
		})
	if err != nil {
		return err
	}
	return runHomeResult(command, append([]string{"port", "front-desk", machine.ID}, strings.Fields(value)...))
}
