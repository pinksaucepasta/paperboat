package mcpcatalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/machineservices"
)

type serviceInput struct {
	Workspace
	Service string `json:"service" jsonschema:"service ID or full name from service_list"`
}

type servicePublishInput struct {
	machineInput
	Target string `json:"target" jsonschema:"a port of the machine (8080), or a host on its local network (192.168.1.10 or nas.lan) or a range (192.168.1.0/24)"`
	Name   string `json:"name" jsonschema:"short name: lowercase letters, digits and dashes"`
	Ports  string `json:"ports,omitempty" jsonschema:"for a host or range: ports people can reach, such as 22,443"`
}

func networkTools() []Tool {
	return []Tool{
		New(Tool{Name: "service_list", Title: "List services", Toolset: "network",
			Description: "List the named services machines publish privately: their own ports, and hosts on their local networks."}, nil, nil,
			func(ctx context.Context, c *Caller, in struct {
				Workspace
				List
				Machines []string `json:"machines,omitempty" jsonschema:"only services of these machines, by name or ID"`
				Search   string   `json:"search,omitempty" jsonschema:"part of a name, target or machine name"`
			}) (any, error) {
				machines, err := c.machines(ctx, in.Machines)
				if err != nil {
					return nil, err
				}
				page, err := c.collect(ctx, in.List, map[string][]string{"machine_id": ids(machines), "q": {in.Search}}, byField("fqdn"), nil, "services")
				return page.each(serviceRow), err
			}),
		New(Tool{Name: "service_publish", Title: "Publish a service", Toolset: "network", Kind: Change, OpenWorld: true, Scope: connectScope,
			Description: "Give a machine's port, or a host on its local network, a private name. The people the policy allows can reach it. Needs the person's approval."}, nil,
			func(in servicePublishInput, names Names) string {
				ports := ""
				if in.Ports != "" {
					ports = " (ports " + strconv.Quote(in.Ports) + ")"
				}
				return fmt.Sprintf("Publish %q%s on %s as the service %q: you, and people your policy allows, can then reach it.", in.Target, ports, names.Machine(in.Machine), in.Name)
			},
			func(ctx context.Context, c *Caller, in servicePublishInput) (any, error) {
				kind, port, target, err := machineservices.ParseTarget(in.Target)
				if err != nil {
					return nil, errors.New("target must be a port, a host or a range on the machine's local network")
				}
				machine, err := c.machine(ctx, in.Machine)
				if err != nil {
					return nil, err
				}
				body := row{"machine_id": text(machine, "id"), "name": in.Name, "kind": kind}
				if port > 0 {
					body["port"] = port
				}
				if target != "" {
					body["target"] = target
				}
				if in.Ports != "" {
					body["ports"] = in.Ports
				}
				var service row
				if err := c.send(ctx, Request{Method: http.MethodPost, Path: Path("services"), Body: body}, &service); err != nil {
					return nil, err
				}
				return serviceRow(service), nil
			}),
		New(Tool{Name: "service_unpublish", Title: "Unpublish a service", Toolset: "network", Kind: Destroy, Idempotent: true, Scope: connectScope,
			Description: "Take a service's private name away. What runs behind it keeps running."}, nil, nil,
			func(ctx context.Context, c *Caller, in serviceInput) (any, error) {
				service, err := c.service(ctx, in.Service)
				if err != nil {
					return nil, err
				}
				err = c.send(ctx, Request{Method: http.MethodDelete, Path: Path("services", text(service, "id"))}, nil)
				return row{"id": text(service, "id"), "name": text(service, "fqdn"), "state": "unpublished"}, err
			}),
		New(Tool{Name: "service_wake", Title: "Wake a device", Toolset: "network", Kind: Change, Idempotent: true, Scope: connectScope,
			Description: "Wake a sleeping device published as a host service: its machine sends a Wake-on-LAN packet. It can take a minute to answer."}, nil, nil,
			func(ctx context.Context, c *Caller, in serviceInput) (any, error) {
				service, err := c.service(ctx, in.Service)
				if err != nil {
					return nil, err
				}
				err = c.send(ctx, Request{Method: http.MethodPost, Path: Path("services", text(service, "id"), "wake")}, nil)
				return row{"id": text(service, "id"), "name": text(service, "fqdn"), "state": "wake packet requested"}, err
			}),
		New(Tool{Name: "lan_discover", Title: "Find local devices", Toolset: "network", Kind: Change, Idempotent: true, Scope: connectScope, Timeout: 90 * time.Second,
			Description: "Ask a machine which devices it sees on its local network, with their addresses, names and makers. It never scans ports."}, nil, nil, discover),
	}
}

func serviceRow(s row) row {
	out := pick(s, "id", "kind", "port", "target", "ports", "address", "host_count")
	out["name"] = text(s, "fqdn")
	if machine := text(s, "machine_alias"); machine != "" {
		out["machine"] = machine
	}
	if reachable, ok := s["reachable_by_you"].(bool); ok && !reachable {
		out["reachable_by_you"] = false
	}
	if mac := text(s, "mac"); mac != "" {
		out["can_wake"] = true
	}
	return out
}

func (c *Caller) service(ctx context.Context, ref string) (row, error) {
	if err := reference("service", ref); err != nil {
		return nil, err
	}
	search := ref
	if !strings.Contains(ref, ".") {
		search = "" // an ID is not searched by the API
	}
	page, err := c.collect(ctx, List{Limit: 200}, map[string][]string{"q": {search}}, nil, func(s row) bool {
		return text(s, "id") == ref || strings.EqualFold(text(s, "fqdn"), ref) || text(s, "name") == ref
	}, "services")
	switch {
	case err != nil:
		return nil, err
	case len(page.Items) == 1:
		return page.Items[0], nil
	case len(page.Items) == 0:
		return nil, fmt.Errorf("there is no service %q in this workspace; service_list shows them", ref)
	}
	return nil, fmt.Errorf("%q is the name of several services; use an ID: %s", ref, strings.Join(ids(page.Items), ", "))
}

// discoverPoll is how often lan_discover looks for the machine's answer (a variable for tests).
var discoverPoll = 2 * time.Second

func discover(ctx context.Context, c *Caller, in struct {
	machineInput
	Search string `json:"search,omitempty" jsonschema:"part of a device's name, address or maker"`
}) (any, error) {
	machine, err := c.machine(ctx, in.Machine)
	if err != nil {
		return nil, err
	}
	id := text(machine, "id")
	if online, _ := machine["online"].(bool); !online {
		return nil, errors.New(in.Machine + " is offline")
	}
	if err := c.send(ctx, Request{Method: http.MethodPost, Path: Path("machines", id, "discover"), Body: row{"warm": true}}, nil); err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, errors.New("the machine did not answer in time; try again")
		case <-time.After(discoverPoll):
		}
		var found row
		if err := c.get(ctx, &found, nil, "machines", id, "discovered"); err != nil {
			return nil, err
		}
		switch text(found, "state") {
		case machineservices.DiscoveryPending:
			continue
		case machineservices.DiscoveryFailed:
			return nil, errors.New("the machine could not look: " + text(found, "error"))
		}
		devices := rows(found, "items")
		if want := strings.ToLower(in.Search); want != "" {
			devices = slices.DeleteFunc(devices, func(d row) bool {
				return !strings.Contains(strings.ToLower(fmt.Sprint(d["ip"], " ", d["vendor"], " ", d["names"])), want)
			})
		}
		for i := range devices {
			devices[i] = pick(devices[i], "ip", "mac", "vendor", "names", "mdns_services", "published_service_id")
		}
		return Page{Items: devices}, nil
	}
}
