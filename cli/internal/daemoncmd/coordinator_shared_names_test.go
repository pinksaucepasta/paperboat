package daemoncmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/testcert"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// A personal and a team machine both named mobiletest-m1 (mobiletest-host1, 2026-12-16) turned off local access for
// every machine. Now the name means the selected workspace's machine, as on the phone, in DNS, browser routes,
// certificates and pb resolve alike; a name two machines of one workspace carry answers for neither, pb doctor
// names it, and every other name keeps working.
func TestCoordinatorNamesFollowTheSelectedWorkspace(t *testing.T) {
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	var issuedMu sync.Mutex
	issued := map[string]string{} // certificate name -> machine
	names := &coordinatorNameClient{}
	c, err := NewCoordinator(CoordinatorConfig{NameClient: names,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, net.ErrClosed },
		IssueCertificate: func(_ context.Context, name, machine string, _ int) (tls.Certificate, error) {
			issuedMu.Lock()
			issued[name] = machine
			issuedMu.Unlock()
			return ca.TLS(name)
		}})
	if err != nil {
		t.Fatal(err)
	}
	c.ctx, c.cancel = context.WithCancel(t.Context())
	defer c.Stop()

	machine := func(id, alias, ip string, port int) (api.UserMachine, api.MachineServicesMachine) {
		return api.UserMachine{ID: id, Alias: alias, AssignedIP: ip, NetworkApproved: true, Online: true, State: "online"},
			api.MachineServicesMachine{MachineID: id, ExpiresAt: time.Now().Add(time.Hour), Services: []api.MachineServicePort{{Port: port}}}
	}
	personal, personalService := machine("machine_personal", "mobiletest-m1", "127.100.1.7", 8765)
	team, teamService := machine("machine_team", "MobileTest-M1", "127.100.1.8", 8765)
	team.Permissions = []string{privateAccessPermission}
	studio, studioService := machine("machine_studio", "studio", "127.100.1.9", 8080)
	twin, twinService := machine("machine_twin", "studio", "127.100.1.10", 8080)
	gone, _ := machine("machine_gone", "studio", "127.100.1.11", 8080)
	gone.State, gone.Online = "revoked", false
	services := []api.MachineServicesMachine{personalService, teamService, studioService, twinService}
	shared := &teamSharedMachines{}

	apply := func(selected string, own, teamMachines []api.UserMachine) {
		t.Helper()
		shared.last = map[string][]api.UserMachine{"mobile-test": teamMachines}
		merged := mergeSharedMachines(own, teamMachines)
		if err := c.ApplyNamedMachines(t.Context(), merged, services, shared.names(selected, own)); err != nil {
			t.Fatalf("%s: apply = %v, want local access up", selected, err)
		}
	}
	gateway := func(host string) (splitdns.BrowserRoute, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		route, ok := c.webRoutes[splitdns.BrowserGatewayHostname].browserRoutes[host]
		return route, ok
	}
	// name -> machine; "" is a name two machines carry (answers for neither), "-" a name no machine here carries
	expect := func(step string, want map[string]string) {
		t.Helper()
		names.mu.Lock()
		published := maps.Clone(names.names)
		names.mu.Unlock()
		for name, id := range want {
			host := name + "." + testBrowserDomain
			_, dns := published[host]
			route, browser := gateway("8765." + host)
			if !browser {
				route, browser = gateway("8080." + host)
			}
			got, err := c.rpcBackend.ResolveMachine(t.Context(), strings.ToUpper(name))
			switch {
			case id == "" && (dns || browser || !errors.Is(err, daemonrpc.ErrMachineNameShared)):
				t.Fatalf("%s: shared %s published=%v browser=%v resolve=%v; want it to answer for neither", step, name, dns, browser, err)
			case id == "-" && (dns || browser || !errors.Is(err, daemonrpc.ErrMachineNotFound)):
				t.Fatalf("%s: %s published=%v browser=%v resolve=%v,%v; want no machine named so", step, name, dns, browser, got, err)
			case id != "" && id != "-" && (!dns || !browser || route.MachineID != id || err != nil || got.GetMachineId() != id):
				t.Fatalf("%s: %s dns=%v browser=%v(%s) resolve=%v,%v; want %s", step, name, dns, browser, route.MachineID, got, err, id)
			}
		}
		issuedMu.Lock()
		for name, id := range issued {
			for alias, owner := range want {
				if strings.Contains(name, "."+alias+".") && id != owner {
					t.Fatalf("%s: certificate %s issued for %s, want %q", step, name, id, owner)
				}
			}
		}
		clear(issued)
		issuedMu.Unlock()
	}

	own := []api.UserMachine{personal, studio, gone}
	apply(personalWorkspace, own, []api.UserMachine{team})
	expect("personal", map[string]string{"mobiletest-m1": "machine_personal", "studio": "machine_studio"})
	if step := c.PendingLocalAccessStep(); step != "" {
		t.Fatalf("pending step %q; a revoked machine shared a live machine's name", step)
	}

	// pb switch mobile-test: names are that workspace's alone, as on the phone; the personal studio keeps its address.
	apply("mobile-test", own, []api.UserMachine{team})
	expect("team", map[string]string{"mobiletest-m1": "machine_team", "studio": "-"})
	if got, err := c.rpcBackend.ResolveMachine(t.Context(), "machine_studio"); err != nil || got.GetAssignedIp() != "127.100.1.9" {
		t.Fatalf("personal studio by ID in the team workspace = %v, %v", got, err)
	}

	// Two personal machines named studio: the name answers for neither, doctor says so, both keep their addresses.
	apply(personalWorkspace, []api.UserMachine{personal, studio, twin}, []api.UserMachine{team})
	expect("shared", map[string]string{"mobiletest-m1": "machine_personal", "studio": ""})
	if step, detail := c.PendingLocalAccessStep(), c.PendingLocalAccessDetail(); step != "machine_name_shared" || detail != "studio (machine_studio, machine_twin)" {
		t.Fatalf("pending = %q %q, want the shared name and its machines", step, detail)
	}
	for id, ip := range map[string]string{"machine_studio": "127.100.1.9", "machine_twin": "127.100.1.10"} {
		got, err := c.rpcBackend.ResolveMachine(t.Context(), id)
		if err != nil || got.GetAssignedIp() != ip || len(got.GetForwardedPorts()) != 1 {
			t.Fatalf("resolve %s = %v, %v; want %s with its port", id, got, err, ip)
		}
	}

	// The twin leaves: studio is unique again and comes back everywhere.
	apply(personalWorkspace, own, []api.UserMachine{team})
	expect("unique again", map[string]string{"mobiletest-m1": "machine_personal", "studio": "machine_studio"})
	if step := c.PendingLocalAccessStep(); step != "" {
		t.Fatalf("pending step %q after the name became unique", step)
	}

	// A revoked personal machine's name is not taken over by the team machine that shares it.
	revoked := personal
	revoked.State, revoked.Online = "revoked", false
	apply(personalWorkspace, []api.UserMachine{revoked, studio}, []api.UserMachine{team})
	expect("revoked personal", map[string]string{"mobiletest-m1": "-", "studio": "machine_studio"})

	// The selected workspace's machine keeps its name while offline: DNS and pb resolve both refuse the other one.
	offline := team
	offline.Online, offline.State = false, "offline"
	apply("mobile-test", own, []api.UserMachine{offline})
	names.mu.Lock()
	_, published := names.names["mobiletest-m1."+testBrowserDomain]
	names.mu.Unlock()
	if _, err := c.rpcBackend.ResolveMachine(t.Context(), "mobiletest-m1"); published || !errors.Is(err, daemonrpc.ErrMachineNotFound) {
		t.Fatalf("offline team machine's name: published=%v resolve=%v; want neither to reach the personal machine", published, err)
	}
	if got, err := c.rpcBackend.ResolveMachine(t.Context(), "machine_personal"); err != nil || got.GetAssignedIp() != "127.100.1.7" {
		t.Fatalf("personal machine by ID = %v, %v", got, err)
	}

	// A listener that fails rewrites the peer table with the same names, never a flat list of every workspace.
	apply(personalWorkspace, own, []api.UserMachine{team})
	c.mu.Lock()
	var failed *guardedRoute
	for _, route := range c.routes {
		if route.machineID == "machine_studio" {
			failed = route
		}
	}
	c.mu.Unlock()
	c.retireFailedRoute(failed, errors.New("listener closed"))
	if got, err := c.rpcBackend.ResolveMachine(t.Context(), "mobiletest-m1"); err != nil || got.GetMachineId() != "machine_personal" {
		t.Fatalf("after a failed listener mobiletest-m1 = %v, %v; want the personal machine", got, err)
	}
}

// A name two machines of the workspace carry is shared; the same machine listed twice is one machine; the table is
// capped.
func TestNameMachinesSharesANameTwoMachinesCarry(t *testing.T) {
	names := daemonrpc.NameMachines([]daemonrpc.NamedMachine{{ID: "a", Alias: "X"}, {ID: "b", Alias: "dup"}, {ID: "c", Alias: "DUP"},
		{ID: "s", Alias: "both"}, {ID: "s", Alias: "both"}, {ID: "", Alias: ""}})
	if want := map[string]string{"x": "a", "both": "s"}; !maps.Equal(names.Owner, want) {
		t.Fatalf("owner = %v, want %v", names.Owner, want)
	}
	if len(names.Shared) != 1 || strings.Join(names.Shared["dup"], ",") != "b,c" {
		t.Fatalf("shared = %v, want dup for b and c only", names.Shared)
	}
	many := make([]daemonrpc.NamedMachine, 4*peernetwork.MaxEndpoints+1)
	for i := range many {
		many[i] = daemonrpc.NamedMachine{ID: fmt.Sprint("machine_", i), Alias: fmt.Sprint("m", i)}
	}
	if got := len(daemonrpc.NameMachines(many).Owner); got != 4*peernetwork.MaxEndpoints {
		t.Fatalf("named %d machines, want the cap %d", got, 4*peernetwork.MaxEndpoints)
	}
}
