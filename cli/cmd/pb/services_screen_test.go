package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

const testHostService = `{"id":"svc_1","machine_id":"m1","machine_alias":"homelab","name":"nas","names":["nas.homelab"],"fqdn":"nas.homelab.example.test","kind":"host","scope":"machine","target":"192.168.1.20","ports":[22,80],"address":"127.100.128.5","mac":"aa:bb:cc:00:11:22","can_manage":true,"can_maintain":true,"reachable_by_you":true}`

func servicesScreenCommand(t *testing.T, script *menuScript) (*api.Client, *cobra.Command) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"items":[` + testHostService + `],"total":1}}`))
	}))
	t.Cleanup(server.Close)
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	command := script.command(t.Context())
	command.SetContext(withHomeDependencies(command.Context(), func(d *homeDependencies) {
		d.backend = func(*cobra.Command) (*api.Client, error) { return client, nil }
	}))
	return client, command
}

// The address is one key away in the list and the first row of a service; the commands that fit its ports follow.
func TestServicesScreenCopiesTheAddressFirst(t *testing.T) {
	script := &menuScript{t: t, steps: []menuStep{{pick: "svc_1", key: "ctrl+y"}, {pick: "svc_1"}, {pick: "copy:ssh user@127.100.128.5"}, {pick: "wake"}}}
	_, command := servicesScreenCommand(t, script)
	if err := actionHomeServices(command); !errors.Is(err, selector.ErrCanceled) {
		t.Fatal(err)
	}
	if !slices.Equal(script.copied, []string{"127.100.128.5", "ssh user@127.100.128.5"}) {
		t.Fatalf("copied %q", script.copied)
	}
	assertRuns(t, script.runs, "wake svc_1")
	rows := itemIDs(script.menus[2].Items)
	want := []string{"copy:127.100.128.5", "copy:ssh user@127.100.128.5", "open:http://127.100.128.5:80", "copy:https://nas.homelab.example.test", "name-port", "wake", "ports", "rename", "unpublish"}
	if !slices.Equal(rows, want) {
		t.Fatalf("service rows %q, want %q", rows, want)
	}
}

// Someone who may only use a service gets no row that the server would refuse.
func TestServiceMenuFollowsPermission(t *testing.T) {
	rows := itemIDs(serviceMenuItems(api.Service{Kind: "host", Address: "127.100.128.5", FQDN: "nas.homelab.example.test", MAC: "aa:bb:cc:00:11:22"}))
	if !slices.Equal(rows, []string{"copy:127.100.128.5", "copy:https://nas.homelab.example.test", "wake"}) {
		t.Fatalf("rows %q", rows)
	}
}

func TestPublishOffersFoundAndTypedHosts(t *testing.T) {
	for _, test := range []struct {
		step menuStep
		want string
	}{
		{menuStep{pick: "192.168.1.30"}, "service publish m1 192.168.1.30 --name printer --ports 631 --json"},
		{menuStep{typed: "192.168.1.7/24", pick: "192.168.1.0/24"}, "service publish m1 192.168.1.0/24 --name lan --json"},
		{menuStep{typed: "3000", pick: "3000"}, "service publish m1 3000 --name app --json"},
	} {
		script := &menuScript{t: t, steps: []menuStep{test.step}, answers: map[string]string{"Name for port 3000": "app", "Name for 192.168.1.30": "printer", "Name for 192.168.1.0/24": "lan"}, output: func(args []string) (string, error) {
			if args[0] == "discover" {
				return `{"state":"done","items":[{"ip":"192.168.1.20","names":["nas"],"published_service_id":"svc_1"},{"ip":"192.168.1.30","mac":"aa:bb:cc:00:11:22","name":"HP printer","vendor":"HP","names":["printer"],"sources":["arp","mdns"],"mdns_services":[{"type":"_ipp._tcp","port":631}]}]}`, nil
			}
			return testHostService, nil
		}}
		_, command := servicesScreenCommand(t, script)
		if err := actionPublish(command, &api.UserMachine{ID: "m1", Alias: "homelab"}); err != nil {
			t.Fatal(err)
		}
		assertRuns(t, script.runs, "discover m1 --json", test.want)
		if rows := itemIDs(script.menus[0].Items); !slices.Equal(rows, []string{"192.168.1.30"}) {
			t.Fatalf("offered %q: a published host must not be offered again", rows)
		}
		if title := script.menus[0].Items[0].Title; title != "HP printer" {
			t.Fatalf("the host is called %q, not what the server calls it", title)
		}
		if about := script.menus[0].Items[0].Description; about != "192.168.1.30 · ports 631 · aa:bb:cc:00:11:22 · found by arp, mdns" {
			t.Fatalf("the host is described as %q", about)
		}
		if script.titles[1] != "nas.homelab" {
			t.Fatalf("after publishing the screen is %q", script.titles[1])
		}
	}
}

// A scan that fails still lets a host be typed.
func TestPublishAfterAFailedScan(t *testing.T) {
	script := &menuScript{t: t, steps: []menuStep{{typed: "nas.example.test", pick: "nas.example.test"}}, answers: map[string]string{"Name for nas.example.test": "nas"}, output: func(args []string) (string, error) {
		if args[0] == "discover" {
			return "", errors.New("busy")
		}
		return testHostService, nil
	}}
	_, command := servicesScreenCommand(t, script)
	if err := actionPublish(command, &api.UserMachine{ID: "m1", Alias: "homelab"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script.menus[0].Subtitle, "did not finish") || len(script.runs) != 2 {
		t.Fatalf("subtitle %q, runs %q", script.menus[0].Subtitle, script.runs)
	}
}

func TestExitItemsSayWhichIsInUse(t *testing.T) {
	machines := []api.MachineServicesMachine{{MachineID: "m1", Alias: "homelab"}, {MachineID: "m2", Alias: "office"}}
	items := exitItems(machines, exitnode.Status{State: exitnode.Offline, MachineID: "m2"}, "")
	if items[0].ID != exitOff || items[0].Description != "Use this computer's own network" || !strings.Contains(items[2].Description, "blocked") {
		t.Fatalf("items %+v", items)
	}
	if off := exitItems(machines, exitnode.Status{State: exitnode.Off}, "")[0]; !strings.Contains(off.Description, "own network") {
		t.Fatalf("off row %+v", off)
	}
}

// The exit node screen offers this computer and takes the offer back, also when no other machine is offered.
func TestExitScreenOffersThisComputer(t *testing.T) {
	last := func(machines []api.MachineServicesMachine) (selector.Item, int) {
		items := exitItems(machines, exitnode.Status{State: exitnode.Off}, "self")
		return items[len(items)-1], len(items)
	}
	if row, rows := last(nil); row.ID != exitOffer || rows != 2 {
		t.Fatalf("not offered: %+v, %d rows", row, rows)
	}
	if row, rows := last([]api.MachineServicesMachine{{MachineID: "self", Alias: "me", ExitNode: true}}); row.ID != exitStop || rows != 2 {
		t.Fatalf("offered: %+v, %d rows; this computer is no exit node for itself", row, rows)
	}
}

// Naming a port offers what listens on the machine, known apps first, and passes the chosen address on.
func TestNamePortOffersListeningApps(t *testing.T) {
	items := listeningItems([]api.MachineServicesMachine{{MachineID: "m1", PortNames: []api.PortName{{Name: "shop", Port: 3000}},
		Services: []api.MachineServicePort{{Port: 3000}, {Port: 8096}, {Port: 3000}, {Port: 2000}}}}, "m1")
	if ids := itemIDs(items); !slices.Equal(ids, []string{"8096", "2000", "3000"}) || items[0].Description != "jellyfin" || items[2].Description != "named shop" {
		t.Fatalf("listening %+v", items)
	}
	if rows := portTypedRows("192.168.1.7"); rows != nil {
		t.Fatalf("a host is offered as a port: %+v", rows)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/machine-services" {
			_, _ = w.Write([]byte(`{"data":{"items":[]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{}}`)) // no domain: there is no address to choose
	}))
	t.Cleanup(server.Close)
	script := &menuScript{t: t, steps: []menuStep{{typed: "3000", pick: "3000"}}, answers: map[string]string{"Name for port 3000": "Shop"},
		output: func([]string) (string, error) { return testHostService, nil }}
	command := script.command(t.Context())
	command.SetContext(withHomeDependencies(command.Context(), func(d *homeDependencies) {
		d.backend = func(*cobra.Command) (*api.Client, error) {
			return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
		}
	}))
	if err := actionNamePort(command, &api.UserMachine{ID: "m1", Alias: "homelab"}); err != nil {
		t.Fatal(err)
	}
	assertRuns(t, script.runs, "service publish m1 3000 --name shop --json")
}
